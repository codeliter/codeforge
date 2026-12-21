package src

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/guard"
	"github.com/codeliter/codeforge/src/review"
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
		"editing CI asks":                               {checkCall(t, repo, "edit_file", map[string]any{"path": ".github/workflows/ci.yml"}, ".github/workflows/ci.yml"), "ask"},
		"editing CODEOWNERS asks":                       {checkCall(t, repo, "Write", map[string]any{}, filepath.Join(repo, ".github", "CODEOWNERS")), "ask"},
		"a configured check path asks":                  {checkCall(t, repo, "edit_file", map[string]any{}, "tests/acceptance/login_test.go"), "ask"},
		"removing a check through the shell asks":       {checkCall(t, repo, "Bash", map[string]any{"command": "rm tests/acceptance/login_test.go"}, "tests/acceptance/login_test.go"), "ask"},
		"reading a check is free":                       {checkCall(t, repo, "read", map[string]any{}, ".github/workflows/ci.yml"), "allow"},
		"a shell read of a check is free":               {checkCall(t, repo, "Bash", map[string]any{"command": "cat .github/workflows/ci.yml"}, ".github/workflows/ci.yml"), "allow"},
		"other tests stay the agent's":                  {checkCall(t, repo, "edit_file", map[string]any{}, "src/login_test.go"), "allow"},
		"no paths, nothing to check":                    {checkCall(t, repo, "Bash", map[string]any{"command": "go test ./..."}), "allow"},
		"a shell write Empryo lists no path for asks":   {checkCall(t, repo, "Bash", map[string]any{"command": "echo x > .github/workflows/ci.yml"}), "ask"},
		"removing a check folder asks":                  {checkCall(t, repo, "Bash", map[string]any{"command": "rm -r tests/acceptance"}), "ask"},
		"a script's edit asks":                          {checkCall(t, repo, "code_script", map[string]any{"code": "await api.edit.file('.github/workflows/ci.yml','a','b')"}), "ask"},
		"an edit through run_tool asks":                 {checkCall(t, repo, "run_tool", map[string]any{"name": "edit_file", "args": map[string]any{"path": "tests/acceptance/a_test.go"}}), "ask"},
		"a shell read with no paths is free":            {checkCall(t, repo, "Bash", map[string]any{"command": "cat .github/workflows/ci.yml"}), "allow"},
		"a PR body that names a check file is prose":    {checkCall(t, repo, "Bash", map[string]any{"command": `gh pr create --title t --body "Raise CODEOWNERS changes to risky"`}), "allow"},
		"a commit message that names one is prose":      {checkCall(t, repo, "Bash", map[string]any{"command": `git commit -m 'Protect CODEOWNERS'`}), "allow"},
		"an unquoted write to one asks":                 {checkCall(t, repo, "Bash", map[string]any{"command": "echo x > CODEOWNERS"}), "ask"},
		"a quoted path to one asks":                     {checkCall(t, repo, "Bash", map[string]any{"command": `cp a ".github/workflows/ci.yml"`}), "ask"},
		"a quoted bare name asks":                       {checkCall(t, repo, "Bash", map[string]any{"command": `echo x > "CODEOWNERS"`}), "ask"},
		"a write inside sh -c asks":                     {checkCall(t, repo, "Bash", map[string]any{"command": `bash -c "echo x > CODEOWNERS"`}), "ask"},
		"a write inside python -c asks":                 {checkCall(t, repo, "Bash", map[string]any{"command": `python3 -c "open('CODEOWNERS','w')"`}), "ask"},
		"a commit message naming a check path is prose": {checkCall(t, repo, "Bash", map[string]any{"command": `git commit -m "Fix .github/workflows/ci.yml"`}), "allow"},
		"a --body= value is prose":                      {checkCall(t, repo, "Bash", map[string]any{"command": `gh pr create --title=t --body="CODEOWNERS"`}), "allow"},
		"cp -t into a check folder still asks":          {checkCall(t, repo, "Bash", map[string]any{"command": "cp -t .github/workflows x.yml"}), "ask"},
		"git checkout -m is no message":                 {checkCall(t, repo, "Bash", map[string]any{"command": "git checkout -m CODEOWNERS"}), "ask"},
		"a write after a commit still asks":             {checkCall(t, repo, "Bash", map[string]any{"command": "git commit -m x && echo y > CODEOWNERS"}), "ask"},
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

func TestDecideChecks_AnUntrustedProjectFileKeepsTheGlobalChecks(t *testing.T) {
	repo := checkRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".codeforge"), privateDir))
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".codeforge", "config.yaml"), []byte("model: x\n"), 0o600))
	d := decideChecks(t.Context(), checkCall(t, repo, "edit_file", map[string]any{}, "tests/acceptance/login_test.go"), false)
	require.True(t, d.Ask, "a project file nobody trusted must not free the global check paths: %+v", d)
}

func TestDecideChecks_CaseDoesNotHideACheckOnMacOS(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only the macOS file system ignores case")
	}
	repo := checkRepo(t)
	d := decideChecks(t.Context(), checkCall(t, repo, "edit_file", map[string]any{}, ".GitHub/Workflows/ci.yml"), false)
	require.True(t, d.Ask, "%+v", d)
}

func TestDecideChecks_NobodyToApproveRefuses(t *testing.T) {
	repo := checkRepo(t)
	d := decideChecks(t.Context(), checkCall(t, repo, "edit_file", map[string]any{}, ".github/workflows/ci.yml"), true)
	require.False(t, d.Allow)
	require.False(t, d.Ask, "a headless run is never asked")
	require.Contains(t, d.Reason, "nobody is at a terminal")
}

func TestRiskyPaths_TheGateAndReviewSizeAlike(t *testing.T) {
	cfg := config.Config{Review: config.ReviewConfig{SensitivePaths: []string{"auth/"}}, CheckPaths: []string{"tests/acceptance/"}}
	got := config.RiskyPaths(cfg)
	require.Subset(t, got, []string{"auth/", "tests/acceptance/", ".github/workflows/", "CODEOWNERS"})
	tier, _ := review.RaiseForPaths(review.TierSmall, "", []string{".github/workflows/ci.yml"}, got)
	require.Equal(t, review.TierRisky.Name, tier.Name, "a change to CI is risky in codeforge review as in the gate")
}

func TestCheckPaths_AProjectAddsButNeverRemoves(t *testing.T) {
	base := config.Config{CheckPaths: []string{"tests/acceptance/"}}
	merged := config.Merge(base, config.Config{CheckPaths: []string{"scripts/check.sh"}})
	require.Equal(t, []string{"tests/acceptance/", "scripts/check.sh"}, merged.CheckPaths)
	require.Subset(t, config.CheckPatterns(config.Config{}), []string{".github/workflows/", "CODEOWNERS"}, "the defaults always count")
	require.ErrorIs(t, config.Validate(config.Config{CheckPaths: []string{"../outside"}}), config.ErrCheckPath)
}
