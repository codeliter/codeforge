package src

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/guard"
)

// sandboxedCommand is the internal command a work session's shell call is rewritten to: `codeforge sandboxed B64`, the
// original command line in standard base64. base64 holds no quote, space or shell operator, so no command can break
// out of the wrapper the way it could out of a quoted `sh -c '…'`.
const sandboxedCommand = "sandboxed"

// sandboxedEnv is set on every command codeforge sandboxed runs. Tests that start a sandbox of their own read it to
// skip, since macOS cannot start one inside another. Nothing trusts it to loosen anything.
const sandboxedEnv = "CODEFORGE_SANDBOXED"

// sandboxNote is added to what a sandboxed command prints when it fails, so the agent can tell the sandbox from a bug.
const sandboxNote = "codeforge: this command ran in codeforge's sandbox, which refuses reads of .env files, SSH keys and ~/.netrc; " +
	"an \"Operation not permitted\" on one of those is the sandbox. Use test values instead of real secrets. " +
	"Setuid programs such as ps cannot run in it either: run ps on a line of its own (piping into tail or head is fine)."

var errSandboxedUsage = errors.New("usage: codeforge sandboxed BASE64-COMMAND")

// Sandboxed runs one shell command line, given in base64, under workProfile with the user's shell. It replaces this
// process, so the command's exit code, signals and terminal are the command's own.
func Sandboxed(ctx context.Context, args []string) int {
	line, err := decodeSandboxed(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeforge:", err)
		return 1
	}
	sh := os.Getenv("SHELL")
	// The wrapper around the line is POSIX shell, which fish and the like do not speak.
	if !slices.Contains([]string{"sh", "bash", "zsh", "dash", "ksh"}, filepath.Base(sh)) {
		sh = "/bin/sh"
	}
	argv := []string{sandboxExec, "-p", workProfile(homeDir(), workReaders(ctx)), sh, "-c", sandboxedLine(line)}
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, sandboxedEnv+"=") }), sandboxedEnv+"=1")
	err = syscall.Exec(sandboxExec, argv, env) //nolint:gosec // the command is the agent's, already checked by the guard; the sandbox is the point
	fmt.Fprintln(os.Stderr, "codeforge: starting the sandbox:", err)
	return 1
}

// sandboxedLine runs line and, when it fails, prints sandboxNote to standard error with the line's own exit code kept.
func sandboxedLine(line string) string {
	return line + "\n__cf_status=$?; if [ \"$__cf_status\" -ne 0 ]; then printf '%s\\n' " + shellQuote(sandboxNote) + " >&2; fi; exit \"$__cf_status\""
}

// sandboxedOriginal is the command line a rewritten shell call runs, for the hooks that read the call after it ran
// (Empryo hands them the rewritten input); any other line comes back as it is.
func sandboxedOriginal(command string) string {
	sep := " " + sandboxedCommand + " "
	i := strings.LastIndex(command, sep)
	if i < 0 {
		return command
	}
	// The binary is one shell-quoted word, which may hold spaces; the line is one base64 word.
	if bin := command[:i]; len(bin) < 2 || bin[0] != '\'' || bin[len(bin)-1] != '\'' {
		return command
	}
	if line, err := decodeSandboxed([]string{command[i+len(sep):]}); err == nil {
		return line
	}
	return command
}

func decodeSandboxed(args []string) (string, error) {
	if len(args) != 1 {
		return "", errSandboxedUsage
	}
	raw, err := base64.StdEncoding.DecodeString(args[0])
	if err != nil {
		return "", fmt.Errorf("%w: %w", errSandboxedUsage, err)
	}
	return string(raw), nil
}

// sandboxRewrite is the shell call a work, ticket or chat session runs in its place: the same call, its command
// wrapped in codeforge sandboxed. It returns nil when the call stays as it is: not a shell call, no sandbox on this
// machine, the user turned it off, or a line that runs codeforge, which starts sandboxes of its own. A line that runs
// codeforge beside other commands is refused (refuse != ""), since those would run unsandboxed with it.
func sandboxRewrite(in guard.Input, home string) (updated map[string]any, refuse string) {
	if !slices.Contains([]string{"Bash", "shell", "Shell"}, in.Tool) || runtime.GOOS != "darwin" {
		return nil, ""
	}
	var args map[string]any
	if json.Unmarshal(in.Args, &args) != nil {
		return nil, ""
	}
	line, _ := args["command"].(string) //nolint:errcheck // a missing command leaves nothing to wrap
	if strings.TrimSpace(line) == "" {
		return nil, ""
	}
	if _, err := os.Stat(sandboxExec); err != nil {
		return nil, ""
	}
	if cfg, err := config.ReadFile(home); err == nil && !cfg.WorkSandboxOn() {
		return nil, ""
	}
	switch l := guard.ReadSandboxLine(line); {
	case l.Codeforge && (l.Others || l.Viewer):
		return nil, "codeforge blocked this: run codeforge on a line of its own (piping it into tail or head is fine). " +
			"Its commands start sandboxes of their own, so a line that runs codeforge is not sandboxed, and the other commands on it would run unsandboxed too."
	case l.Codeforge, l.Viewer && !l.Others:
		return nil, ""
	}
	self, err := os.Executable()
	if err != nil {
		return nil, "codeforge blocked this: it cannot find its own binary to run the command in the sandbox: " + err.Error()
	}
	return map[string]any{"command": shellQuote(self) + " " + sandboxedCommand + " " + base64.StdEncoding.EncodeToString([]byte(line))}, ""
}
