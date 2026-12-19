package src

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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

	return append([]string{sandboxExec, "-p", sandboxProfile(repo, homeDir(), secretReaders(ctx))}, argv...), nil
}

// secretHomePaths are the files under the home directory that hold keys a read-only engine has no use for: SSH and GPG
// keys, and the logins of netrc, Docker and Kubernetes. ~/.aws and gcloud stay readable, because a model provider such
// as Bedrock may sign in with them.
var secretHomePaths = []string{".ssh", ".gnupg", ".netrc", ".docker/config.json", ".kube"}

// envFile matches a dotenv file anywhere, and envExample the templates beside it that hold no secrets.
const (
	envFile    = `/\.env(\.[^/]*)?$`
	envExample = `/\.env\.(example|sample|template|dist)$`
)

// sandboxProfile is a Seatbelt policy: the engine may not write the repository (except Empryo's .empryo state) or read
// secrets, whichever command or dependency tries. Only the programs in readers, which git fetches with, may read the
// secrets under home; a program they start is a different process and is refused. The last matching rule wins.
func sandboxProfile(repo, home string, readers []string) string {
	return "(version 1)(allow default)" +
		"(deny file-write* (subpath " + seatbeltQuote(repo) + "))" +
		"(allow file-write* (subpath " + seatbeltQuote(filepath.Join(repo, ".empryo")) + "))" +
		secretRules(home, readers, secretHomePaths)
}

// workSecretPaths are the secrets refused to the commands of a work session. Docker, Kubernetes and GPG stay readable:
// that agent runs infrastructure commands and signs commits when the user asks it to.
var workSecretPaths = []string{".ssh", ".netrc"}

// workProfile is the Seatbelt policy each shell command of a work, ticket or chat session runs under: it may write
// anything the user can, but neither it nor any program it starts (a dependency's install script, a test) may read a
// .env file or the SSH keys and netrc logins under home. Only readers may read those.
func workProfile(home string, readers []string) string {
	return "(version 1)(allow default)" + secretRules(home, readers, workSecretPaths)
}

func seatbeltQuote(p string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
}

// secretRules refuses reads of dotenv files anywhere (their templates excepted) and of paths under home, except to the
// programs in readers; a program they start is a different process and is refused. The last matching rule wins.
func secretRules(home string, readers, paths []string) string {
	var b strings.Builder
	b.WriteString(`(deny file-read* (regex #"` + envFile + `"))` + `(allow file-read* (regex #"` + envExample + `"))`)
	if home == "" {
		return b.String()
	}
	var except strings.Builder
	for _, r := range readers {
		except.WriteString(" (require-not (process-path " + seatbeltQuote(r) + "))")
	}
	for _, p := range paths {
		b.WriteString("(deny file-read* (require-all (subpath " + seatbeltQuote(filepath.Join(home, p)) + ")" + except.String() + "))")
	}
	return b.String()
}

// workReaders are secretReaders and ssh-keygen, which signs the commits of a work session with an SSH key.
func workReaders(ctx context.Context) []string {
	readers := secretReaders(ctx)
	for _, p := range []string{"/usr/bin/ssh-keygen", lookPath("ssh-keygen")} {
		if r, err := filepath.EvalSymlinks(p); err == nil && p != "" && !slices.Contains(readers, r) {
			readers = append(readers, r)
		}
	}
	return readers
}

func lookPath(name string) string {
	p, _ := exec.LookPath(name) //nolint:errcheck // a program not on PATH has no path to allow
	return p
}

// secretReaders are the programs git fetches with, resolved to the files the kernel sees: ssh for SSH remotes and
// git's HTTP helpers, which read ~/.netrc. git runs the ssh on PATH, so that one counts as well as the system's.
// Neither prints a private key.
func secretReaders(ctx context.Context) []string {
	var paths []string
	add := func(p string) {
		if r, err := filepath.EvalSymlinks(p); err == nil && !slices.Contains(paths, r) {
			paths = append(paths, r)
		}
	}
	for _, name := range []string{"ssh"} {
		add("/usr/bin/" + name)
		if p, err := exec.LookPath(name); err == nil {
			add(p)
		}
	}
	if out, err := exec.CommandContext(ctx, "git", "--exec-path").Output(); err == nil {
		dir := strings.TrimSpace(string(out))
		add(filepath.Join(dir, "git-remote-https"))
		add(filepath.Join(dir, "git-remote-http"))
	}
	return paths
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
	full := append([]string{"-p", sandboxProfile(resolved, homeDir(), secretReaders(ctx))}, argv...)
	return exec.CommandContext(ctx, sandboxExec, full...)
}
