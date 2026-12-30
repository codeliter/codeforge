package guard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// logCall is one call in a session log; an empty out is a call that never ended.
func logCall(t *testing.T, id, turn, tool string, args any, out string) string {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	text, err := json.Marshal(out)
	require.NoError(t, err)
	s := fmt.Sprintf(`{"k":"tool-start","tabId":"t","turnId":%q,"toolCallId":%q,"name":%q,"args":%s}`+"\n", turn, id, tool, raw)
	if out != "" {
		s += fmt.Sprintf(`{"k":"tool-end","tabId":"t","turnId":%q,"toolCallId":%q,"output":{"type":"text","value":%s}}`+"\n", turn, id, text)
	}
	return s
}

func command(c string) map[string]any { return map[string]any{"command": c} }

func TestStanding_APickIsNotLostToHowItWasLogged(t *testing.T) {
	const viaRunTool = "User selected: push\n[ask_user is in your tool list: call it directly, not through run_tool.]"
	long := "git commit -q -m x && git push 2>/dev/null; npx build | python3 -c 'print(1)' " + strings.Repeat("y", 500)
	option := func(label, value string) map[string]any {
		return map[string]any{"options": []map[string]any{{"label": label, "value": value}}}
	}
	cut := func(at int) map[string]any { return command(long[:at] + fmt.Sprintf("… (+%d chars)", len(long)-at)) }
	pick := logCall(t, "q", "1", "ask_user", map[string]any{}, "User selected: push")
	for _, tc := range []struct {
		name, log string
		push      bool
	}{
		{"asked through run_tool", logCall(t, "q", "1", "run_tool", map[string]any{"name": "ask_user", "args": map[string]any{}}, viaRunTool), true},
		{"its own long call, cut in the log", pick + logCall(t, "now", "1", "shell", cut(90), ""), true},
		{"its own long call, cut inside a redirect", pick + logCall(t, "now", "1", "shell", cut(strings.Index(long, "/null")), ""), true},
		{"another long call beside it", pick + logCall(t, "x", "1", "shell", command("python3 -c 'edit()' … (+90 chars)"), "") + logCall(t, "now", "1", "shell", cut(90), ""), false},
		{"an edit cut off in an earlier turn", logCall(t, "e", "0", "edit_file", map[string]any{"path": "a.go"}, "") + pick, true},
		{"an edit cut off after the pick", pick + logCall(t, "e", "1", "edit_file", map[string]any{"path": "a.go"}, "") + logCall(t, "r", "2", "read", map[string]any{}, "ok"), false},
		{"another value for Commit and push", logCall(t, "q", "1", "ask_user", option("Commit and push", "yes"), "User selected: yes"), true},
		{"another value for Not yet", logCall(t, "q", "1", "ask_user", option("Not yet", "no"), "User selected: no"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			require.NoError(t, os.WriteFile(path, []byte(tc.log), 0o600))
			facts, ok := ReadSessionFacts(path, shellCall(t, "shell", long))
			require.True(t, ok)
			_, push := CommitAllowed(facts.Standing(func([]FileEdit) bool { return true }))
			require.Equal(t, tc.push, push)
		})
	}
}

func TestStanding_LaterCallsUndoAPickOnlyWhenTheyChangedSomething(t *testing.T) {
	ask := func(id, answer string) string {
		return logCall(t, id, "1", "ask_user", map[string]any{}, "User selected: "+answer)
	}
	parse := logCall(t, "c", "1", "shell", command("python3 -c 'print(1)'"), "1")
	openPR := logCall(t, "p", "1", "shell", command("gh pr create --draft"), "url")
	for _, tc := range []struct {
		name, log string
		changed   bool
		want      []string
	}{
		{"nothing changed", ask("a", "push") + ask("b", "pr") + parse, false, []string{"push", "pr"}},
		{"something changed", ask("a", "push") + parse, true, nil},
		{"a newer commit only is not widened", ask("a", "push") + parse + ask("b", "commit"), false, []string{"commit"}},
		{"a pick that opened its pull request", ask("a", "pr") + openPR + parse, false, nil},
		{"a pull request picked before a commit pick", ask("a", "pr") + parse + ask("b", "push"), false, []string{"pr", "push"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			require.NoError(t, os.WriteFile(path, []byte(tc.log), 0o600))
			facts, ok := ReadSessionFacts(path)
			require.True(t, ok)
			require.Equal(t, tc.want, facts.Standing(func([]FileEdit) bool { return tc.changed }))
		})
	}
}

func TestRunsIn(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o700))
	a, b := filepath.Join(root, "a"), filepath.Join(root, "a", "b")
	for _, tc := range []struct {
		command string
		dir     string // one that must be among them, "" when they cannot be read
	}{
		{"git commit -m 'cd $X'", root},
		{"cd a && git commit -m x", a},
		{"cd a; cd b; git push", b},
		{"if true; then cd a; fi; git push", a},
		{"git -c user.name=x -C a/b commit -m x", b},
		{"bash -c 'cd a && git push'", a},
		{`git -C "$W" commit -m x`, ""},
		{"cd missing && git push", ""},
		{"git --git-dir=/x/.git push", ""},
		{"GIT_DIR=/x/.git git push", ""},
	} {
		in := shellCall(t, "shell", tc.command)
		in.Cwd = root
		dirs, ok := RunsIn(in)
		require.Equal(t, tc.dir != "", ok, tc.command)
		if ok {
			require.Contains(t, dirs, tc.dir, tc.command)
		}
	}
}
