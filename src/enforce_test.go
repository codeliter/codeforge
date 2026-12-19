package src

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEnsureEnforced_RemovesOldPrePushHook(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "--local", "hook.codeforge.event", "pre-push")
	git("config", "--local", "hook.codeforge.command", "codeforge pre-push")
	t.Chdir(dir)

	require.NoError(t, ensureEnforced(t.Context(), "codeforge"))
	require.Empty(t, gitConfig(t.Context(), dir, "hook.codeforge.command"), "pushes are no longer gated")
	require.NoError(t, ensureEnforced(t.Context(), "codeforge"), "running again is a no-op")
}

func TestRemoveGHShim(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bin", "gh")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), privateDir))
	require.NoError(t, removeGHShim(dir), "no gh is a no-op")

	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+shimMagic+"\nexec codeforge gh-shim \"$@\"\n"), execPerm))
	require.NoError(t, removeGHShim(dir))
	require.NoFileExists(t, p, "our shim is removed")

	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\nsomeone else\n"), execPerm))
	require.NoError(t, removeGHShim(dir))
	require.FileExists(t, p, "never delete a gh we did not write")
}

func TestHelp(t *testing.T) {
	for _, a := range []string{"help", "-h", "--help"} {
		require.True(t, isHelp(a))
	}
	require.Contains(t, helpText, "gate ")
	require.NotContains(t, helpText, "allow RULE")
}

func TestSandboxProfile(t *testing.T) {
	p := sandboxProfile(`/r/my "repo"`, "/Users/me")
	require.Contains(t, p, `(deny file-write* (subpath "/r/my \"repo\""))`)
	require.True(t, strings.Index(p, "deny") < strings.Index(p, `allow file-write*`), "the .empryo allow comes last so it wins")
	require.Contains(t, p, `(deny file-read* (subpath "/Users/me/.ssh"))`)
	require.Less(t, strings.Index(p, `(subpath "/Users/me/.ssh")`), strings.Index(p, `(literal "/Users/me/.ssh/known_hosts")`),
		"known_hosts is allowed after the .ssh deny so git over SSH keeps working")
	require.Less(t, strings.Index(p, envFile), strings.Index(p, envExample), "a .env template is allowed after the .env deny")
	require.NotContains(t, p, ".aws", "a provider may sign in with ~/.aws")
	require.NotContains(t, sandboxProfile("/r", ""), "/.ssh", "no home, no home rules")
}

// TestSandboxProfileRefusesSecrets runs the profile through sandbox-exec: a command in it cannot read a .env file or an
// SSH key, but still reads the repository, a .env template and known_hosts.
func TestSandboxProfileRefusesSecrets(t *testing.T) {
	if _, err := os.Stat(sandboxExec); err != nil {
		t.Skip("needs macOS sandbox-exec")
	}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	files := map[string]bool{
		filepath.Join(repo, ".env"):                false,
		filepath.Join(repo, "sub", ".env.local"):   false,
		filepath.Join(home, ".ssh", "id_ed25519"):  false,
		filepath.Join(home, ".netrc"):              false,
		filepath.Join(repo, "main.go"):             true,
		filepath.Join(repo, ".env.example"):        true,
		filepath.Join(home, ".ssh", "known_hosts"): true,
		filepath.Join(home, ".aws", "config"):      true,
	}
	for f := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(f), privateDir))
		require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
	}
	for f, readable := range files {
		err := exec.CommandContext(t.Context(), sandboxExec, "-p", sandboxProfile(repo, home), "cat", f).Run()
		if readable {
			require.NoError(t, err, "%s stays readable", f)
		} else {
			require.Error(t, err, "%s is refused", f)
		}
	}
}
