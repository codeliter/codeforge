package src

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/codeliter/codeforge/src/guard"
)

const sandboxExec = "/usr/bin/sandbox-exec"

var errNoSandbox = errors.New("review mode needs an OS sandbox; only macOS sandbox-exec is supported so far")

// readOnlyRepo wraps a command so the operating system refuses every write inside the repository,
// except Empryo's own .empryo state. This replaces guessing which commands write.
func readOnlyRepo(ctx context.Context, argv []string) ([]string, error) {
	if runtime.GOOS != "darwin" {
		return nil, errNoSandbox
	}
	if _, err := os.Stat(sandboxExec); err != nil {
		return nil, fmt.Errorf("review mode needs %s: %w", sandboxExec, err)
	}

	wd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("finding working directory: %w", err)
	}
	repo, err := guard.RepoRoot(ctx, wd)
	if err != nil {
		repo = wd
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		return nil, fmt.Errorf("resolving repository: %w", err)
	}

	return append([]string{sandboxExec, "-p", sandboxProfile(repo, homeDir())}, argv...), nil
}

// secretHomePaths are the files under the home directory that hold keys a read-only engine has no use for: SSH and GPG
// keys, and the logins of netrc, Docker and Kubernetes. ~/.aws and gcloud stay readable, because a model provider such
// as Bedrock may sign in with them.
var secretHomePaths = []string{".ssh", ".gnupg", ".netrc", ".docker/config.json", ".kube"}

// sshPublicFiles stay readable so git over SSH still works through the ssh agent, which holds the keys itself.
var sshPublicFiles = []string{".ssh/known_hosts", ".ssh/config"}

// envFile matches a dotenv file anywhere, and envExample the templates beside it that hold no secrets.
const (
	envFile    = `/\.env(\.[^/]*)?$`
	envExample = `/\.env\.(example|sample|template|dist)$`
)

// sandboxProfile is a Seatbelt policy: the engine may not write the repository (except Empryo's .empryo state) or read
// secrets, whichever command or dependency tries. The last matching rule wins.
func sandboxProfile(repo, home string) string {
	q := func(p string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"` }
	var b strings.Builder
	b.WriteString("(version 1)(allow default)" +
		"(deny file-write* (subpath " + q(repo) + "))" +
		"(allow file-write* (subpath " + q(filepath.Join(repo, ".empryo")) + "))" +
		`(deny file-read* (regex #"` + envFile + `"))` +
		`(allow file-read* (regex #"` + envExample + `"))`)
	if home != "" {
		for _, p := range secretHomePaths {
			b.WriteString("(deny file-read* (subpath " + q(filepath.Join(home, p)) + "))")
		}
		for _, p := range sshPublicFiles {
			b.WriteString("(allow file-read* (literal " + q(filepath.Join(home, p)) + "))")
		}
	}
	return b.String()
}

// homeDir is the resolved home directory, or "" when there is none, which leaves only the dotenv rule.
func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(home); err == nil {
		return r
	}
	return home
}

// sandboxCommand builds an exec.Cmd for a read-only juror.
func sandboxCommand(ctx context.Context, repo string, argv []string) *exec.Cmd {
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		resolved = repo
	}
	full := append([]string{"-p", sandboxProfile(resolved, homeDir())}, argv...)
	return exec.CommandContext(ctx, sandboxExec, full...)
}
