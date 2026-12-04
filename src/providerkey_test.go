package src

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeEmpryoKeys is an Empryo that lists one provider and records the key it is given.
func fakeEmpryoKeys(t *testing.T) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "args")
	script := filepath.Join(dir, "empryo.tmp")
	body := "#!/bin/sh\ncase \"$1\" in\n--list-providers) echo 'deepseek           No key  (DEEPSEEK_API_KEY)' ;;\n--set-key) printf '%s\\n' \"$@\" > " + log + " ;;\nesac\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o700))
	bin = filepath.Join(dir, "empryo")
	require.NoError(t, os.Rename(script, bin)) // written whole before it runs
	return bin, log
}

func TestProviderKey_TheKeyComesFromItsVariableNeverAnArgument(t *testing.T) {
	bin, log := fakeEmpryoKeys(t)
	home := t.TempDir()
	var out strings.Builder

	t.Setenv("DEEPSEEK_API_KEY", "")
	err := runProviderKey(t.Context(), home, bin, []string{"deepseek"}, &out)
	require.ErrorAs(t, err, new(keyNotGivenError))
	require.ErrorContains(t, err, "request_secret (name DEEPSEEK_API_KEY)", "the agent is told what to ask for")

	t.Setenv("DEEPSEEK_API_KEY", " sk-abc \n")
	require.NoError(t, runProviderKey(t.Context(), home, bin, []string{"deepseek"}, &out))
	got, err := os.ReadFile(log)
	require.NoError(t, err)
	require.Equal(t, "--set-key\ndeepseek\nsk-abc\n", string(got))
	require.NotContains(t, out.String(), "sk-abc", "the key is never printed")

	require.ErrorIs(t, runProviderKey(t.Context(), home, bin, []string{"nope"}, &out), errUnknownProvider)
	require.ErrorIs(t, runProviderKey(t.Context(), home, bin, []string{"deepseek", "sk-abc"}, &out), errProviderKeyUsage, "a key on the command line is refused")
}
