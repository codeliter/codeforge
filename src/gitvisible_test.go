package src

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/guard"
)

// committedRepo is a repository holding a.go and an ignored folder out/, all committed.
func committedRepo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("out/\n"), 0o600))
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x"}} {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	return dir
}

func TestChangedForGit_OnlyWhatTheSessionLeftToCommit(t *testing.T) {
	now := time.Now()
	hourAgo := now.Add(-time.Hour)
	ran := []guard.FileEdit{{From: now.Add(-time.Minute), To: now.Add(time.Minute)}}
	write := func(t *testing.T, repo, name string, at time.Time) {
		t.Helper()
		p := filepath.Join(repo, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), privateDir))
		require.NoError(t, os.WriteFile(p, []byte("package b\n"), 0o600))
		require.NoError(t, os.Chtimes(p, at, at))
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, repo string)
		edits []guard.FileEdit
		want  bool
	}{
		{"a file the edit tool named", func(t *testing.T, r string) { write(t, r, "a.go", hourAgo) }, []guard.FileEdit{{Path: "a.go"}}, true},
		{"a new file in a new folder", func(t *testing.T, r string) { write(t, r, "new/b.go", hourAgo) }, []guard.FileEdit{{Path: "new/b.go"}}, true},
		{"another tab's change, not the named file", func(t *testing.T, r string) { write(t, r, "a.go", now) }, []guard.FileEdit{{Path: "b.go"}}, false},
		{"an ignored file", func(t *testing.T, r string) { write(t, r, "out/b.go", now) }, []guard.FileEdit{{Path: "out/b.go"}}, false},
		{"a scratch file", func(t *testing.T, r string) { write(t, r, ".empryo/tmp/k.sh", now) }, []guard.FileEdit{{Path: ".empryo/tmp/k.sh"}}, false},
		{"a file outside any repository", func(*testing.T, string) {}, []guard.FileEdit{{Path: filepath.Join(t.TempDir(), "x")}}, false},
		{"a command that wrote scratch only, in a checkout another tab changed", func(t *testing.T, r string) {
			write(t, r, "a.go", hourAgo)
			write(t, r, ".empryo/tmp/k", now)
		}, ran, false},
		{"a new file of another tab, beside the build output of a command", func(t *testing.T, r string) {
			write(t, r, "b.go", hourAgo)
			write(t, r, "out/bin", now)
		}, ran, false},
		{"a command that changed a file", func(t *testing.T, r string) { write(t, r, "a.go", now) }, ran, true},
		{"a command that deleted a file", func(t *testing.T, r string) { require.NoError(t, os.Remove(filepath.Join(r, "a.go"))) }, ran, true},
		{"a command that moved an old file", func(t *testing.T, r string) {
			require.NoError(t, os.Chtimes(filepath.Join(r, "a.go"), hourAgo, hourAgo))
			require.NoError(t, os.Rename(filepath.Join(r, "a.go"), filepath.Join(r, "b.go")))
		}, ran, true},
		{"a time nobody recorded counts", func(t *testing.T, r string) { write(t, r, "a.go", hourAgo) }, []guard.FileEdit{{}}, true},
		{"nothing left uncommitted", func(*testing.T, string) {}, ran, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := committedRepo(t)
			tc.setup(t, repo)
			require.Equal(t, tc.want, changedForGit(t.Context(), repo, tc.edits))
		})
	}
}

// A screenshot copied to the scratch folder, while another tab had work uncommitted, once held back an answer.
func TestDecideWalkthrough_AScratchCopyHoldsNothingBack(t *testing.T) {
	repo := committedRepo(t)
	hourAgo := time.Now().Add(-time.Hour)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package b\n"), 0o600))
	require.NoError(t, os.Chtimes(filepath.Join(repo, "a.go"), hourAgo, hourAgo))
	at := strconv.FormatInt(time.Now().UnixMilli(), 10)
	log := filepath.Join(t.TempDir(), "log.jsonl")
	end := func(args string) guard.Decision {
		body := `{"k":"tool-start","ts":` + at + `,"toolCallId":"c","name":"shell","args":` + args + "}\n" +
			`{"k":"tool-end","ts":` + at + `,"toolCallId":"c","output":{"type":"text","value":""}}` + "\n"
		require.NoError(t, os.WriteFile(log, []byte(body), 0o600))
		return decideWalkthrough(t.Context(), guard.Input{Tool: "final_response", Cwd: repo, Args: json.RawMessage(`{"answer":"x"}`), Transcript: log}, false)
	}
	require.True(t, end(`{"command":"cp ~/Desktop/shot.png \"$EMPRYO_TMP/shot.png\""}`).Allow)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package c\n"), 0o600))
	require.False(t, end(`{"command":"cp x.go a.go"}`).Allow, "its own change is still asked about")
}
