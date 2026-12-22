package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEdits_AScratchWriteIsNoEdit(t *testing.T) {
	call := func(tool string, args map[string]any) Input {
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		return Input{Tool: tool, Args: raw}
	}
	for c, want := range map[string]bool{
		`cp ~/Desktop/shot.png "$EMPRYO_TMP/shot.png"`:            false,
		`echo x > $EMPRYO_TMP/k && cat $EMPRYO_TMP/k`:             false,
		`mkdir -p "${EMPRYO_TMP}/a" && touch "${EMPRYO_TMP}/a/b"`: false,
		`rm -rf /repo/.empryo/tmp/tabs/1/out`:                     false,
		`echo x > $EMPRYO_TMP/k; echo y > a.go`:                   true,
		`cp "$EMPRYO_TMP/a.go" a.go`:                              true,
		`mv a.go "$EMPRYO_TMP/a.go"`:                              true,
		`cp -t src "$EMPRYO_TMP/a.go"`:                            true,
		`cp --target-directory=src "$EMPRYO_TMP/a.go"`:            true,
		`echo x > $EMPRYO_TMP/../../../../a.go`:                   true,
		`echo x > $EMPRYO_TMP/$p`:                                 true,
		`echo x > $EMPRYO_TMP/a$(cat p)`:                          true,
		`EMPRYO_TMP=src; echo x > $EMPRYO_TMP/a.go`:               true,
		`echo x > .empryo/tmp/k`:                                  true, // relative to wherever a cd went
		`python3 -c 'open("a.go","w")' > $EMPRYO_TMP/log`:         true,
		`tee "$EMPRYO_TMP/a" a.go`:                                true,
		`ln -s /repo/a.go "$EMPRYO_TMP/a.go"`:                     true,
	} {
		require.Equal(t, want, Edits(call("shell", map[string]any{"command": c})), c)
	}
	require.False(t, Edits(call("edit_file", map[string]any{"path": ".empryo/tmp/tabs/1/pr.md"})))
	require.False(t, Edits(call("run_tool", map[string]any{"name": "edit_file", "args": map[string]any{"path": "/repo/.empryo/tmp/pr.md"}})))
	require.True(t, Edits(call("edit_file", map[string]any{"path": ".empryo/tmp/../../a.go"})))
	require.True(t, Edits(call("edit_file", map[string]any{"path": ".empryo/notes.md"})))
}

func TestReadSessionFacts_AScratchFileKeepsThePick(t *testing.T) {
	line := func(id, name, args, out string) string {
		return `{"k":"tool-start","toolCallId":"` + id + `","name":"` + name + `","args":` + args + "}\n" +
			`{"k":"tool-end","toolCallId":"` + id + `","output":{"type":"text","value":"` + out + `"}}` + "\n"
	}
	answers := func(pick, path string) []string {
		p := filepath.Join(t.TempDir(), "log.jsonl")
		log := line("a", "ask_user", `{}`, "User selected: "+pick) + line("b", "edit_file", `{"path":"`+path+`"}`, "ok")
		require.NoError(t, os.WriteFile(p, []byte(log), 0o600))
		got, ok := WalkthroughAnswers(p)
		require.True(t, ok)
		return got
	}
	const scratch = ".empryo/tmp/pr.md"
	require.True(t, PRAllowed(answers(AnswerPR, scratch)))
	_, push := CommitAllowed(answers(AnswerPush, scratch))
	require.True(t, push)
	require.False(t, PostAllowed(answers(AnswerPost, scratch)), "the reply may be read from that file")
	require.False(t, PRAllowed(answers(AnswerPR, "a.go")))
}

func TestCheck_AValueAssignedInALoopIsNoLearningCall(t *testing.T) {
	for _, c := range []string{
		`gh pr create --body "codeforge asks for the user"; for i in $(seq 9); do s=$(gh pr checks 1); echo "$s"; done`,
		`for f in codeforge/*.go; do n=$(grep -c x "$f"); echo $n; done`,
		`if true; then d=$(date); fi; echo codeforge $d`,
	} {
		require.Empty(t, rules(Check(c, false)), c)
	}
	for _, c := range []string{
		`for i in 1; do $(echo codeforge) observe; done`,
		`if true; then code$(echo forge) observe; fi`,
		`for i in 1; do codeforge $(echo observe); done`,
		`for i in 1; do s=$(echo codeforge); $s observe; done`,
		`while ! $(echo codeforge) learn accept 1; do :; done`,
	} {
		require.NotEmpty(t, rules(Check(c, false)), c)
	}
}
