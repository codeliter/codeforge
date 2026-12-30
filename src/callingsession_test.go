package src

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The hook runs under Empryo's shared engine (900), beside the window that holds the session (502) and the codeforge
// that launched it (500). Another codeforge (600) has a window of its own (602).
func TestHook_ACommitUnderASharedEngineFindsItsSession(t *testing.T) {
	old := processParents
	t.Cleanup(func() { processParents = old })
	processParents = func(context.Context) map[int]int {
		return map[int]int{os.Getppid(): 900, 900: 1, 500: 10, 501: 500, 502: 501, 600: 10, 602: 600, 10: 1}
	}
	const unreadable = "transcript cannot be read"
	for _, tc := range []struct {
		name     string
		launcher string
		sessions map[int]string // the lock's process, and the session's log
		blocked  string
	}{
		{"the user picked commit", "500", map[int]string{502: logAnswered}, ""},
		{"beside another window's session", "500", map[int]string{502: logAnswered, 602: logEdited}, ""},
		{"the user picked nothing", "500", map[int]string{502: logEdited}, "has not walked through the change"},
		{"another window's pick grants nothing", "500", map[int]string{502: logEdited, 602: logAnswered}, "has not walked through the change"},
		{"only another window is open", "500", map[int]string{602: logAnswered}, unreadable},
		{"a lock left by a process that is gone", "500", map[int]string{777: logAnswered}, unreadable},
		{"two sessions under one launch", "500", map[int]string{501: logAnswered, 502: logAnswered}, unreadable},
		{"no launcher named", "", map[int]string{502: logAnswered}, unreadable},
		{"Empryo starts the hook itself", "", map[int]string{900: logAnswered}, unreadable}, // not in the sibling's folder
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace, sibling := t.TempDir(), t.TempDir()
			for name, value := range map[string]string{
				"CODEFORGE_GUARD": "", modeEnv: modeWork, noAskEnv: "", respondEnv: "", modeJudgeEnv: "",
				launchPIDEnv: tc.launcher, launchDirEnv: workspace,
			} {
				t.Setenv(name, value)
			}
			for pid, log := range tc.sessions {
				session := filepath.Join(workspace, ".empryo", "sessions", "s"+strconv.Itoa(pid))
				require.NoError(t, os.MkdirAll(session, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(session, "session.jsonl"), []byte(log), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(session, "writer.lock"), fmt.Appendf(nil, `{"pid":%d}`, pid), 0o600))
			}
			call, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "shell", "cwd": sibling,
				"tool_input": map[string]string{"command": "git commit -m x"}})
			require.NoError(t, err)
			var stderr strings.Builder
			code := runHook(t.Context(), t.TempDir(), strings.NewReader(string(call)), &stderr)
			if tc.blocked == "" {
				require.Equal(t, 0, code, stderr.String())
				return
			}
			require.Equal(t, hookExitBlock, code)
			require.Contains(t, stderr.String(), tc.blocked)
		})
	}
}

func TestLaunchCommand_NamesTheLauncherForTheHooks(t *testing.T) {
	t.Setenv(launchPIDEnv, "1234")
	t.Setenv(launchDirEnv, "/elsewhere")
	_, env, err := launchCommand(t.Context(), t.TempDir(), "/not-an-executable", modeChat, []string{"--session-id", "abcdef12"})
	require.NoError(t, err)
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.Contains(t, env, launchPIDEnv+"="+strconv.Itoa(os.Getpid()))
	require.Contains(t, env, launchDirEnv+"="+wd)
	require.NotContains(t, env, launchPIDEnv+"=1234", "an outer codeforge's window is not this one")
}
