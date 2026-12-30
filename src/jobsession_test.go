package src

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/jobs"
)

// The hook names the launch on a line that runs codeforge job, and on no other.
func TestHook_AJobIsToldWhichLaunchItIsIn(t *testing.T) {
	const dir = "/work/it's here"
	for _, tc := range []struct {
		name, command, launcher string
		told                    bool
	}{
		{"scheduling", "codeforge job add --at +1m -- make", "500", true},
		{"waiting", "codeforge job wait j1 | tail -5", "500", true},
		{"before a separator", "codeforge job list;", "500", true},
		{"another codeforge command", "codeforge gate", "500", false},
		{"job as another command's argument", "codeforge explain job", "500", false},
		{"no launch to name", "codeforge job list", "", false},
		{"a launch that is no process", "codeforge job list", "1; rm x", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, value := range map[string]string{
				"CODEFORGE_GUARD": "", modeEnv: modeWork, noAskEnv: "", respondEnv: "", modeJudgeEnv: "",
				launchPIDEnv: tc.launcher, launchDirEnv: dir,
			} {
				t.Setenv(name, value)
			}
			var out, stderr bytes.Buffer
			old := hookOut
			hookOut = &out
			t.Cleanup(func() { hookOut = old })
			require.Equal(t, 0, runHook(t.Context(), t.TempDir(), strings.NewReader(hookCall(tc.command)), &stderr), stderr.String())
			if !tc.told {
				require.Empty(t, out.String())
				return
			}
			var answer map[string]map[string]any
			require.NoError(t, json.Unmarshal(out.Bytes(), &answer), out.String())
			updated, ok := answer["hookSpecificOutput"]["updatedInput"].(map[string]any)
			require.True(t, ok, out.String())
			command, ok := updated["command"].(string)
			require.True(t, ok)
			require.True(t, strings.HasSuffix(command, "; "+tc.command), command)

			// The line as the shell reads it, with codeforge replaced by a function that prints what it was told.
			script := `codeforge() { printf '%s %s' "$` + launchPIDEnv + `" "$` + launchDirEnv + `"; }` + "\n" + command
			got, err := exec.CommandContext(t.Context(), "sh", "-c", script).Output()
			require.NoError(t, err)
			require.Equal(t, tc.launcher+" "+dir, string(got))
		})
	}
}

func TestJobAdd_UnderASharedEngineKeepsItsSession(t *testing.T) {
	oldParents, oldRunner := processParents, startRunner
	t.Cleanup(func() { processParents, startRunner = oldParents, oldRunner })
	processParents = func(context.Context) map[int]int { return map[int]int{os.Getppid(): 900, 900: 1, 500: 1, 502: 500} }
	startRunner = func(context.Context, jobs.Store, *jobs.Job) error { return nil }

	workspace := t.TempDir()
	session := filepath.Join(workspace, ".empryo", "sessions", "s1")
	require.NoError(t, os.MkdirAll(session, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(session, "writer.lock"), fmt.Appendf(nil, `{"pid":%d}`, 502), 0o600))
	t.Setenv("CODEFORGE_GUARD", "")
	t.Setenv(launchPIDEnv, "500")
	t.Setenv(launchDirEnv, workspace)
	t.Chdir(t.TempDir())

	st := jobs.Store{Dir: t.TempDir()}
	var out strings.Builder
	require.NoError(t, jobAdd(t.Context(), st, []string{"--at", "+1m", "--", "true"}, &out, time.Now()))
	id := strings.Fields(strings.TrimPrefix(out.String(), "codeforge job: scheduled "))[0]
	j, err := st.Load(id)
	require.NoError(t, err)
	require.Equal(t, "s1", j.Session, out.String())
	require.Equal(t, workspace, j.Workspace)
}
