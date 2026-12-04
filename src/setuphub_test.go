package src

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/forms"
)

func TestParseProviderList(t *testing.T) {
	got := parseProviderList("PROVIDER  STATUS\nanthropic          No key  (ANTHROPIC_API_KEY)\nsubscriptions      Ready\nopencode-go        Ready  (OPENCODE_GO_API_KEY)\n\n")
	require.Equal(t, []providerStatus{
		{name: "anthropic", status: "No key", env: "ANTHROPIC_API_KEY"},
		{name: "subscriptions", status: "Ready", ready: true},
		{name: "opencode-go", status: "Ready", env: "OPENCODE_GO_API_KEY", ready: true},
	}, got)
	options := providerOptions(got)
	require.False(t, slices.ContainsFunc(options, func(o forms.Option) bool { return o.Value == "key:subscriptions" }), "the signed-in subscriptions are not a key")
	require.True(t, slices.ContainsFunc(options, func(o forms.Option) bool { return o.Value == "login:claude" && o.Group == "Subscription" }))
}

// freshMachine is a machine with nothing set up but an IDE, and Homebrew.
func freshMachine(t *testing.T) setupEnv {
	t.Helper()
	return setupEnv{
		home: t.TempDir(), out: io.Discard, brew: true,
		empryo:    func() string { return "" },
		providers: func(context.Context, string) []providerStatus { return nil },
		git:       func() check { return check{name: "git", ok: true, note: "2.54"} },
		gh:        func() check { return check{name: "gh", note: "not signed in; run `gh auth login`"} },
		ide:       func() (string, []foundIDE) { return "", []foundIDE{{ideSpec: ideSpec{ID: "zed", Name: "Zed"}}} },
		persona:   func() (bool, bool, string) { return false, false, "" },
	}
}

func TestSetupSteps_AStepWaitsForTheOneBefore(t *testing.T) {
	steps := setupSteps(t.Context(), freshMachine(t))
	byKey := func(k string) setupStep {
		i := slices.IndexFunc(steps, func(s setupStep) bool { return s.key == k })
		require.GreaterOrEqual(t, i, 0, k)
		return steps[i]
	}
	require.NotNil(t, byKey("empryo").run, "Empryo installs")
	require.Nil(t, byKey("providers").run, "providers wait for Empryo")
	require.Contains(t, byKey("providers").status, "waits for Empryo")
	require.Nil(t, byKey("models").run, "models wait for a provider")
	require.True(t, byKey("git").ok)
	require.Contains(t, byKey("gh").status, "gh auth login")
	require.True(t, byKey("ide").ok, "one IDE is the one")
	require.NotNil(t, byKey("persona").run)

	f := setupField(steps, "")
	require.Equal(t, setupAll, f.Value, "Enter sets up everything left")
	require.Equal(t, "Done", f.Options[len(f.Options)-1].Label)
}

func TestSetupSteps_ConnectedProvidersOpenTheModelSteps(t *testing.T) {
	env := freshMachine(t)
	env.empryo = func() string { return "/bin/empryo" }
	env.providers = func(context.Context, string) []providerStatus {
		return []providerStatus{{name: "subscriptions", ready: true}, {name: "openai"}}
	}
	steps := setupSteps(t.Context(), env)
	for _, k := range []string{"providers", "order", "models"} {
		i := slices.IndexFunc(steps, func(s setupStep) bool { return s.key == k })
		require.NotNil(t, steps[i].run, k)
	}
	require.Contains(t, steps[1].status, "subscriptions")
	require.True(t, steps[1].ok)
}

func TestSetupHub_EverythingLeftRunsEachStepInOrderAndEndsWithThePersona(t *testing.T) {
	env := freshMachine(t)
	var ran []string
	installed := false
	env.empryo = func() string {
		if installed {
			return "/bin/empryo"
		}
		return ""
	}
	old := setupAsk
	t.Cleanup(func() { setupAsk = old })
	asks := 0
	setupAsk = func(_ string, f forms.Field) (forms.Answer, error) {
		asks++
		return forms.Answer{Value: f.Value}, nil
	}
	// Each step is stood in for by recording it; Empryo's install makes the provider step appear.
	wrap := func(steps []setupStep) []setupStep {
		for i := range steps {
			k := steps[i].key
			if steps[i].run == nil {
				continue
			}
			steps[i].run = func(context.Context) error {
				ran = append(ran, k)
				if k == "empryo" {
					installed = true
				}
				if k == "persona" {
					return errPersonaNext
				}
				return nil
			}
		}
		return steps
	}
	oldSteps := setupStepsFor
	setupStepsFor = func(ctx context.Context, e setupEnv) []setupStep { return wrap(oldSteps(ctx, e)) }
	t.Cleanup(func() { setupStepsFor = oldSteps })

	persona, err := runSetupHub(t.Context(), env)
	require.NoError(t, err)
	require.True(t, persona, "the persona comes next, from init")
	require.Equal(t, []string{"empryo", "providers", "gh", "persona"}, ran, "the provider step appears once Empryo is in, and each step is tried once")
	require.Equal(t, 1, asks, "one Enter on the checklist")
}

func TestSetupHub_EscLeavesWithoutRunningAnything(t *testing.T) {
	old := setupAsk
	t.Cleanup(func() { setupAsk = old })
	setupAsk = func(string, forms.Field) (forms.Answer, error) { return forms.Answer{}, forms.ErrAborted }
	persona, err := runSetupHub(t.Context(), freshMachine(t))
	require.NoError(t, err)
	require.False(t, persona)
}

func TestSetupSteps_WithoutHomebrewAMissingToolSaysWhereToGetIt(t *testing.T) {
	env := freshMachine(t)
	env.brew = false
	env.gh = func() check { return check{name: "gh", note: "not installed; get it from https://cli.github.com"} }
	steps := setupSteps(t.Context(), env)
	i := slices.IndexFunc(steps, func(s setupStep) bool { return s.key == "gh" })
	require.NotNil(t, steps[i].run, "Enter on it is never a dead row")
	require.ErrorContains(t, steps[i].run(t.Context()), "https://cli.github.com")
}

func TestConnectProviders_AKeyIsReadHiddenAndHandedToEmpryo(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "empryo")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+log+"\n"), 0o700))
	env := freshMachine(t)
	connected := false
	env.providers = func(context.Context, string) []providerStatus {
		return []providerStatus{{name: "deepseek", env: "DEEPSEEK_API_KEY", ready: connected}}
	}
	oldAsk, oldSecret := setupAsk, readSecret
	t.Cleanup(func() { setupAsk, readSecret = oldAsk, oldSecret })
	var notes []string
	setupAsk = func(_ string, f forms.Field) (forms.Answer, error) {
		notes = append(notes, f.Description)
		if len(notes) == 1 {
			return forms.Answer{Value: "key:deepseek"}, nil
		}
		return forms.Answer{Value: setupDone}, nil
	}
	readSecret = func() ([]byte, error) { connected = true; return []byte("  sk-123\n"), nil }
	require.NoError(t, connectProviders(t.Context(), env, bin))
	got, err := os.ReadFile(log)
	require.NoError(t, err)
	require.Equal(t, "--set-key\ndeepseek\nsk-123\n", string(got), "trimmed, and to the provider picked")
	require.Contains(t, notes[1], "Connected deepseek.")

	readSecret = func() ([]byte, error) { return []byte("\n"), nil }
	require.ErrorIs(t, saveProviderKey(t.Context(), env, bin, "deepseek"), errNoKey)
}
