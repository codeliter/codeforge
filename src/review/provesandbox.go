package review

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const sandboxExec = "/usr/bin/sandbox-exec"

// SandboxedGo returns the GoRunner a gate runs proof tests with, or nil where no OS sandbox is available, which turns
// Prove off. A proof test is code a model wrote, so it runs with no network and may write only to the temporary
// directory and go's build cache: never to the repository, the home directory or anything else.
func SandboxedGo(ctx context.Context) GoRunner {
	if runtime.GOOS != "darwin" {
		return nil
	}
	if _, err := os.Stat(sandboxExec); err != nil {
		return nil
	}
	cache, err := exec.CommandContext(ctx, "go", "env", "GOCACHE").Output()
	if err != nil {
		return nil
	}
	writable := []string{resolved(os.TempDir()), resolved(strings.TrimSpace(string(cache)))}
	return func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
		argv := append([]string{"-p", proofProfile(writable, resolved(dir)), "go"}, args...)
		cmd := exec.CommandContext(ctx, sandboxExec, argv...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), env...)
		Bound(cmd)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		Reap(cmd)
		return out.Bytes(), err //nolint:wrapcheck // the caller reads the output, not the error
	}
}

// proofProfile is a Seatbelt policy: everything is readable, nothing reaches the network, and only writable and the
// null devices take writes, never the tree the test runs in, even one inside writable. For file writes the last
// matching rule wins.
func proofProfile(writable []string, tree string) string {
	q := func(p string) string { return `"` + strings.NewReplacer(`\\`, `\\\\`, `"`, `\\"`).Replace(p) + `"` }
	var allow strings.Builder
	for _, w := range writable {
		allow.WriteString(" (subpath " + q(w) + ")")
	}
	return "(version 1)(allow default)(deny network*)(deny file-write*)" +
		"(allow file-write*" + allow.String() + ` (literal "/dev/null") (literal "/dev/dtracehelper"))` +
		"(deny file-write* (subpath " + q(tree) + "))"
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}
