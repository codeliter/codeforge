package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func shellCall(t *testing.T, tool, command string) Input {
	t.Helper()
	args, err := json.Marshal(map[string]any{"command": command})
	require.NoError(t, err)
	return Input{Tool: tool, Args: args}
}

func TestGitWrites(t *testing.T) {
	for _, tc := range []struct {
		command      string
		commit, push bool
	}{
		{"git status", false, false},
		{"git commit -m 'Open the Map row'", true, false},
		{"git add -A && git commit -m x && git push", true, true},
		{"git -C sub push -u origin HEAD", false, true},
		{"/usr/bin/git commit --amend --no-edit", true, false},
		{"echo 'git push' > notes.txt", false, false},
		{"git log --grep commit", false, false},
		{"cd sub; git merge main", true, false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			commit, push := GitWrites(shellCall(t, "shell", tc.command))
			require.Equal(t, []bool{tc.commit, tc.push}, []bool{commit, push})
		})
	}
	args, err := json.Marshal(map[string]any{"action": "commit", "message": "x"})
	require.NoError(t, err)
	commit, _ := GitWrites(Input{Tool: "git", Args: args})
	require.True(t, commit, "Empryo's git tool counts too")
	nested, err := json.Marshal(map[string]any{"name": "shell", "args": map[string]any{"command": "git push"}})
	require.NoError(t, err)
	_, push := GitWrites(Input{Tool: "run_tool", Args: nested})
	require.True(t, push, "and a shell run through run_tool")
}

func TestOpensPR(t *testing.T) {
	for command, want := range map[string]bool{
		"gh pr create --draft --title x --body y": true,
		"git push -u origin HEAD && gh pr create": true,
		"gh stack submit":                         true,
		"gh pr view 3":                            false,
		"echo 'gh pr create'":                     false,
	} {
		require.Equal(t, want, OpensPR(shellCall(t, "shell", command)), command)
	}
	require.True(t, PRAllowed([]string{"push", "pr"}))
	require.False(t, PRAllowed([]string{"push"}), "pushing is not opening a PR")
}

func TestPostsReply(t *testing.T) {
	for command, want := range map[string]bool{
		"gh api repos/o/r/pulls/7/comments/123/replies -f body='Fixed in abc.'":  true,
		"gh pr comment 7 --body 'Thanks'":                                        true,
		"gh api repos/o/r/pulls/7/comments --paginate":                           false,
		"gh api repos/o/r/issues/7/comments -f body=x":                           true,
		"gh pr view 7 --comments":                                                false,
		"gh pr review 7 --comment --body-file c.md":                              true,
		"gh api graphql -f query='mutation { addPullRequestReviewThreadReply }'": true,
		"gh api graphql -f query='query { viewer { login } }'":                   false,
	} {
		require.Equal(t, want, PostsReply(shellCall(t, "shell", command)), command)
	}
	require.True(t, PostAllowed([]string{"skip", "post"}))
	require.False(t, PostAllowed([]string{"post", "skip"}), "the latest answer decides")
	require.False(t, PostAllowed(nil))
}

// transcript writes an Empryo session log from tool calls: "edit", or "ask:ANSWER" for a question the user answered.
func transcript(t *testing.T, events ...string) string {
	t.Helper()
	var b strings.Builder
	for i, e := range events {
		id := "call" + string(rune('a'+i))
		switch {
		case e == "edit":
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"edit_file","args":{}}` + "\n")
		case e == "ask-deferred:push":
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"run_tool","args":{"name":"ask_user","args":{}}}` + "\n")
			b.WriteString(`{"k":"tool-end","toolCallId":"` + id + `","output":{"type":"text","value":"User selected: push"}}` + "\n")
		case strings.HasPrefix(e, "ask:"):
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"ask_user","args":{}}` + "\n")
			b.WriteString(`{"k":"tool-end","toolCallId":"` + id + `","output":{"type":"text","value":"User selected: ` + e[4:] + `"}}` + "\n")
		case e == "posted":
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"shell","args":{"command":"gh pr comment 7 -b x"}}` + "\n")
		case e == "user:commit":
			b.WriteString(`{"k":"user","ui":{"role":"user","content":"commit"}}` + "\n")
		}
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(b.String()), 0o600))
	return path
}

func TestCommitAllowed_OnlyAPickSinceTheLastEditCounts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		events       []string
		commit, push bool
	}{
		{"nothing asked", []string{"edit"}, false, false},
		{"commit typed in the chat is no answer", []string{"edit", "user:commit"}, false, false},
		{"commit only", []string{"edit", "ask:commit"}, true, false},
		{"commit and push", []string{"edit", "ask:push"}, true, true},
		{"not yet", []string{"edit", "ask:wait"}, false, false},
		{"opened in the IDE, then commit only", []string{"edit", "ask:open", "ask:commit"}, true, false},
		{"commit only, then push asked again", []string{"edit", "ask:commit", "ask:push"}, true, true},
		{"an edit after the answer needs a new one", []string{"edit", "ask:push", "edit"}, false, false},
		{"a question asked through run_tool", []string{"edit", "ask-deferred:push"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers, ok := WalkthroughAnswers(transcript(t, tc.events...))
			require.True(t, ok)
			commit, push := CommitAllowed(answers)
			require.Equal(t, []bool{tc.commit, tc.push}, []bool{commit, push})
		})
	}
	answers, ok := WalkthroughAnswers(transcript(t, "ask:post", "posted"))
	require.True(t, ok)
	require.False(t, PostAllowed(answers), "one answer posts one reply")
	answers, _ = WalkthroughAnswers(transcript(t, "ask:post", "posted", "ask:post"))
	require.True(t, PostAllowed(answers))
	_, ok = WalkthroughAnswers(filepath.Join(t.TempDir(), "missing.jsonl"))
	require.False(t, ok)
}
