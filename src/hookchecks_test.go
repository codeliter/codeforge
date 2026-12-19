package src

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/guard"
)

// checkRepo is a Git repository in a fresh home whose global configuration adds tests/acceptance/ to the check paths.
func checkRepo(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codeforge"), privateDir))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".codeforge", "config.yaml"), []byte("check_paths: [tests/acceptance/]\n"), 0o600))
	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q").CombinedOutput()
	require.NoError(t, err, string(out))
	return repo
}

func checkCall(t *testing.T, repo, tool string, args map[string]any, paths ...string) guard.Input {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	return guard.Input{Tool: tool, Cwd: repo, Args: raw, Paths: paths}
}

func TestDecideChecks(t *testing.T) {
	repo := checkRepo(t)
	for name, tc := range map[string]struct {
		in   guard.Input
		want string // allow, ask
	}{
		"editing CI asks":                         {checkCall(t, repo, "edit_file", map[string]any{"path": ".github/workflows/ci.yml"}, ".github/workflows/ci.yml"), "ask"},
		"editing CODEOWNERS asks":                 {checkCall(t, repo, "Write", map[string]any{}, filepath.Join(repo, ".github", "CODEOWNERS")), "ask"},
		"a configured check path asks":            {checkCall(t, repo, "edit_file", map[string]any{}, "tests/acceptance/login_test.go"), "ask"},
		"removing a check through the shell asks": {checkCall(t, repo, "Bash", map[string]any{"command": "rm tests/acceptance/login_test.go"}, "tests/acceptance/login_test.go"), "ask"},
		"reading a check is free":                 {checkCall(t, repo, "read", map[string]any{}, ".github/workflows/ci.yml"), "allow"},
		"a shell read of a check is free":         {checkCall(t, repo, "Bash", map[string]any{"command": "cat .github/workflows/ci.yml"}, ".github/workflows/ci.yml"), "allow"},
		"other tests stay the agent's":            {checkCall(t, repo, "edit_file", map[string]any{}, "src/login_test.go"), "allow"},
		"no paths, nothing to check":              {checkCall(t, repo, "Bash", map[string]any{"command": "go test ./..."}), "allow"},
	} {
		t.Run(name, func(t *testing.T) {
			d := decideChecks(t.Context(), tc.in, false)
			switch tc.want {
			case "allow":
				require.True(t, d.Allow, d.Reason)
			case "ask":
				require.True(t, d.Ask, "%+v", d)
				require.Contains(t, d.Reason, "decides whether a change passes")
			}
		})
	}
}

func TestDecideChecks_NobodyToApproveRefuses(t *testing.T) {
	repo := checkRepo(t)
	d := decideChecks(t.Context(), checkCall(t, repo, "edit_file", map[string]any{}, ".github/workflows/ci.yml"), true)
	require.False(t, d.Allow)
	require.False(t, d.Ask, "a headless run is never asked")
	require.Contains(t, d.Reason, "nobody is at a terminal")
}

func TestCheckPaths_AProjectAddsButNeverRemoves(t *testing.T) {
	base := config.Config{CheckPaths: []string{"tests/acceptance/"}}
	merged := config.Merge(base, config.Config{CheckPaths: []string{"scripts/check.sh"}})
	require.Equal(t, []string{"tests/acceptance/", "scripts/check.sh"}, merged.CheckPaths)
	require.Subset(t, config.CheckPatterns(config.Config{}), []string{".github/workflows/", "CODEOWNERS"}, "the defaults always count")
	require.ErrorIs(t, config.Validate(config.Config{CheckPaths: []string{"../outside"}}), config.ErrCheckPath)
}
