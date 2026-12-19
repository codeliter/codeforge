package src

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/guard"
)

// skipInWorkSandbox skips a test that cannot pass inside codeforge's work sandbox, where an agent runs this suite.
func skipInWorkSandbox(t *testing.T, why string) {
	t.Helper()
	if os.Getenv(sandboxedEnv) == "1" {
		t.Skip("inside codeforge's work sandbox: " + why)
	}
}

func requireWorkSandbox(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("needs macOS sandbox-exec")
	}
	if _, err := os.Stat(sandboxExec); err != nil {
		t.Skip("needs macOS sandbox-exec")
	}
	if os.Getenv(sandboxedEnv) == "1" {
		t.Skip("already in codeforge's sandbox, and macOS cannot start one inside another")
	}
}

func shellCall(t *testing.T, command string) guard.Input {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"command": command, "timeout": 30})
	require.NoError(t, err)
	return guard.Input{Tool: "Bash", Cwd: "/", Args: raw}
}

func TestSandboxRewrite(t *testing.T) {
	requireWorkSandbox(t)
	home := t.TempDir()

	updated, refuse := sandboxRewrite(shellCall(t, "go test ./... 2>&1 | tail -n 20"), home)
	require.Empty(t, refuse)
	command, ok := updated["command"].(string)
	require.True(t, ok, "%v", updated)
	require.NotContains(t, updated, "timeout", "Empryo merges updatedInput into the call, so the other fields stay as they are")
	words := strings.Fields(command)
	require.Len(t, words, 3, "the binary, the internal command and one base64 word: nothing a quote can break")
	require.Equal(t, sandboxedCommand, words[1])
	line, err := decodeSandboxed(words[2:])
	require.NoError(t, err)
	require.Equal(t, "go test ./... 2>&1 | tail -n 20", line)

	updated, refuse = sandboxRewrite(shellCall(t, "codeforge gate 2>&1 | tail -n 50"), home)
	require.Nil(t, updated, "codeforge starts sandboxes of its own")
	require.Empty(t, refuse)

	updated, refuse = sandboxRewrite(shellCall(t, "ps aux | head -n 20"), home)
	require.Nil(t, updated, "ps is setuid, which a sandboxed process cannot start, and reads no files")
	require.Empty(t, refuse)

	updated, _ = sandboxRewrite(shellCall(t, "ps aux; cat .env"), home)
	require.NotNil(t, updated, "anything beside ps still runs in the sandbox")

	updated, refuse = sandboxRewrite(shellCall(t, "codeforge gate; cat .env"), home)
	require.Nil(t, updated)
	require.Contains(t, refuse, "a line of its own", "the cat would run unsandboxed beside codeforge")

	raw, err := json.Marshal(map[string]any{"path": "a.go"})
	require.NoError(t, err)
	updated, _ = sandboxRewrite(guard.Input{Tool: "edit_file", Args: raw}, home)
	require.Nil(t, updated, "only shell calls run programs")

	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codeforge"), privateDir))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".codeforge", "config.yaml"), []byte("work_sandbox: false\n"), 0o600))
	updated, refuse = sandboxRewrite(shellCall(t, "go test ./..."), home)
	require.Nil(t, updated, "the user turned it off in the global file")
	require.Empty(t, refuse)
}

func TestHook_WorkModeRunsShellCallsInTheSandbox(t *testing.T) {
	requireWorkSandbox(t)
	t.Setenv(modeEnv, modeWork)
	t.Setenv("CODEFORGE_GUARD", "")
	var out bytes.Buffer
	old := hookOut
	hookOut = &out
	t.Cleanup(func() { hookOut = old })

	var stderr strings.Builder
	code := runHook(t.Context(), t.TempDir(), strings.NewReader(hookCall("go test ./...")), &stderr)
	require.Equal(t, 0, code, stderr.String())
	// Empryo's hook answer uses camelCase keys, so it is read as a map rather than a tagged struct.
	var answer map[string]map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &answer), out.String())
	updated, ok := answer["hookSpecificOutput"]["updatedInput"].(map[string]any)
	require.True(t, ok, out.String())
	require.Contains(t, updated["command"], " sandboxed ")
}

// TestWorkProfile runs a line the way codeforge sandboxed does: a .env file and an SSH key cannot be read, the failure
// says why and keeps its exit code, and writing the project still works.
func TestWorkProfile(t *testing.T) {
	requireWorkSandbox(t)
	repo, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".env"), []byte("KEY=s3cr3t-value\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".ssh"), privateDir))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("key"), 0o600))
	run := func(line string) (string, int) {
		cmd := exec.CommandContext(t.Context(), sandboxExec, "-p", workProfile(home, nil), "/bin/sh", "-c", sandboxedLine(line))
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if err != nil {
			require.ErrorAs(t, err, &exit)
			return string(out), exit.ExitCode()
		}
		return string(out), 0
	}

	out, code := run("cat .env")
	require.Equal(t, 1, code, out)
	require.Contains(t, out, "codeforge's sandbox")
	require.NotContains(t, out, "s3cr3t-value")

	out, code = run("cat " + filepath.Join(home, ".ssh", "id_ed25519"))
	require.NotZero(t, code, out)

	out, code = run("echo built > out.txt && cat out.txt; exit 0")
	require.Zero(t, code, out)
	require.Contains(t, out, "built", "a work command writes the project")
	require.NotContains(t, out, "codeforge's sandbox", "a passing command prints no note")

	_, code = run("exit 7")
	require.Equal(t, 7, code, "the command's exit code is kept")
}

func TestSandboxedOriginal_LearningSeesTheCommandTheAgentWrote(t *testing.T) {
	wrapped := "'/usr/local/bin/codeforge' sandboxed " + base64.StdEncoding.EncodeToString([]byte("go test ./..."))
	require.Equal(t, "go test ./...", sandboxedOriginal(wrapped))
	require.Equal(t, "go test ./...", sandboxedOriginal("go test ./..."))
	require.Equal(t, "x sandboxed !!", sandboxedOriginal("x sandboxed !!"), "not base64: left as it is")
	spaced := "'/Users/me/My Tools/codeforge' sandboxed " + base64.StdEncoding.EncodeToString([]byte("make test"))
	require.Equal(t, "make test", sandboxedOriginal(spaced), "a binary path with a space is one quoted word")
	require.Equal(t, "echo sandboxed aGk=", sandboxedOriginal("echo sandboxed aGk="), "only a quoted binary is a wrapper")
}

func TestDecodeSandboxed(t *testing.T) {
	_, err := decodeSandboxed(nil)
	require.ErrorIs(t, err, errSandboxedUsage)
	_, err = decodeSandboxed([]string{"not base64!"})
	require.ErrorIs(t, err, errSandboxedUsage)
	line, err := decodeSandboxed([]string{base64.StdEncoding.EncodeToString([]byte("echo 'a'\"b\""))})
	require.NoError(t, err)
	require.Equal(t, `echo 'a'"b"`, line)
}
