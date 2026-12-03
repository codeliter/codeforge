package src

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// commitCall is a PreToolUse call that runs command in a session whose transcript is log.
func commitCall(t *testing.T, command, log string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "shell", "cwd": "/",
		"transcript_path": path, "tool_input": map[string]string{"command": command}})
	require.NoError(t, err)
	return string(raw)
}

const (
	logEdited    = `{"k":"tool-start","toolCallId":"e1","name":"edit_file","args":{}}` + "\n"
	logAnswered  = logEdited + `{"k":"tool-start","toolCallId":"q1","name":"ask_user","args":{}}` + "\n" + `{"k":"tool-end","toolCallId":"q1","output":{"value":"User selected: commit"}}` + "\n"
	walkthroughQ = "ask_user"
)

func TestHook_ACommitWaitsForTheWalkthrough(t *testing.T) {
	for _, tc := range []struct {
		name, mode, command, log string
		headless, blocked        bool
	}{
		{"work mode, nothing asked", modeWork, "git commit -m x", logEdited, false, true},
		{"ticket mode, the user picked commit", modeTicket, "git commit -m x", logAnswered, false, false},
		{"commit only does not push", modeChat, "git push", logAnswered, false, true},
		{"the first, headless turn never commits", modeWork, "git commit -m x", logAnswered, true, true},
		{"other commands run", modeWork, "go test ./...", logEdited, false, false},
		{"a PR waits for its own answer", modeTicket, "gh pr create --draft", logAnswered, false, true},
		{"respond's first pass commits its fixes", "respond-first", "git commit -m fix", logEdited, true, false},
		{"respond's first pass never pushes", "respond-first", "git push", logEdited, true, true},
		{"respond mode is not gated", "respond", "git commit -m x", logEdited, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEFORGE_GUARD", "")
			t.Setenv(respondEnv, "")
			if tc.mode == "respond-first" {
				tc.mode = modeTicket
				t.Setenv(respondEnv, "1")
			}
			t.Setenv(modeEnv, tc.mode)
			t.Setenv(noAskEnv, "")
			if tc.headless {
				t.Setenv(noAskEnv, "1")
			}
			var stderr strings.Builder
			code := runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, tc.command, tc.log)), &stderr)
			if !tc.blocked {
				require.Equal(t, 0, code, stderr.String())
				return
			}
			require.Equal(t, hookExitBlock, code)
			if !tc.headless {
				require.Contains(t, stderr.String(), walkthroughQ, "the refusal says how to ask")
			}
		})
	}
}
