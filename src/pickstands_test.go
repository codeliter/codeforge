package src

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A pick stands through commands that changed nothing, and a real edit after it asks again, in whichever repository the
// commit is made.
func TestHook_APickStandsUntilTheChangeMoves(t *testing.T) {
	const reads = `python3 -c 'print(1)'`
	for _, tc := range []struct {
		name    string
		in      string // the repository the commit is made in: "here", "beside", or "unread" for a folder only the shell knows
		since   string // the command run after the pick
		write   string // the repository that command wrote to, "" for none
		old     bool   // the file it wrote was given an old time
		blocked bool
	}{
		{name: "a command that only reads", in: "here", since: reads},
		{name: "a command that wrote", in: "here", since: reads, write: "here", blocked: true},
		{name: "a write with its time set back", in: "here", since: reads, write: "here", old: true, blocked: true},
		{name: "a commit beside, nothing written", in: "beside", since: reads},
		{name: "a commit beside, written there", in: "beside", since: reads, write: "beside", blocked: true},
		{name: "a commit somewhere unread", in: "unread", since: reads, blocked: true},
		{name: "a commit somewhere unread, nothing run since", in: "unread", since: "go test ./..."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, value := range map[string]string{
				"CODEFORGE_GUARD": "", modeEnv: modeWork, noAskEnv: "", respondEnv: "", modeJudgeEnv: "",
			} {
				t.Setenv(name, value)
			}
			repos := map[string]string{"here": committedRepo(t), "beside": committedRepo(t)}
			// The change the user picked for is older than the command that followed the pick.
			for _, r := range repos {
				require.NoError(t, os.WriteFile(filepath.Join(r, "a.go"), []byte("package b\n"), 0o600))
			}
			ran := time.Now().Add(time.Hour)
			if tc.write != "" {
				ran = time.Now()
				p := filepath.Join(repos[tc.write], "new.go")
				require.NoError(t, os.WriteFile(p, []byte("package b\n"), 0o600))
				if tc.old {
					past := time.Now().Add(-time.Hour)
					require.NoError(t, os.Chtimes(p, past, past))
				}
			}
			since, err := json.Marshal(tc.since)
			require.NoError(t, err)
			log := logEdited + `{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{}}` + "\n" +
				`{"k":"tool-end","toolCallId":"q","output":{"value":"User selected: commit"}}` + "\n" +
				fmt.Sprintf(`{"k":"tool-start","toolCallId":"s","name":"shell","args":{"command":%s},"ts":%d}`+"\n", since, ran.UnixMilli()) +
				fmt.Sprintf(`{"k":"tool-end","toolCallId":"s","output":{"value":"1"},"ts":%d}`+"\n", ran.Add(time.Second).UnixMilli())
			path := filepath.Join(t.TempDir(), "session.jsonl")
			require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
			command := map[string]string{"here": "git commit -m x", "beside": "cd " + repos["beside"] + " && git commit -m x", "unread": "git -C $W commit -m x"}[tc.in]
			call, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "shell", "cwd": repos["here"],
				"transcript_path": path, "tool_input": map[string]string{"command": command}})
			require.NoError(t, err)
			var stderr strings.Builder
			code := runHook(t.Context(), t.TempDir(), strings.NewReader(string(call)), &stderr)
			if tc.blocked {
				require.Equal(t, hookExitBlock, code)
				require.Contains(t, stderr.String(), "since your last edit")
				return
			}
			require.Equal(t, 0, code, stderr.String())
		})
	}
}
