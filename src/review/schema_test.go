package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/effort"
)

// fakeEmpryo writes an engine that prints result and records its arguments.
func fakeEmpryo(t *testing.T, result string) (bin, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	bin, argsFile = filepath.Join(dir, "empryo"), filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\ncat <<'EOF'\n" + result + "\nEOF\n"
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o700)) //nolint:gosec // an executable test double
	return bin, argsFile
}

const structuredResult = `{"output":"","steps":2,"tokens":{"input":10,"output":4,"reasoning":3},"cost":0.01,
"resolvedModel":{"provider":"deepseek","id":"deepseek-v4-pro-0813"},
"structured":{"verdict":"fail","summary":"s","blocking":[{"file":"a.go","line":3,"what":"bad"}],"should":[]}}`

func TestReview_UsesTheResponseSchemaAndItsStructuredAnswer(t *testing.T) {
	bin, args := fakeEmpryo(t, structuredResult)
	var got []string
	rv := EmpryoReviewer{Bin: bin, Model: "deepseek/deepseek-v4-pro", Dir: t.TempDir(), Tier: TierSmall,
		Sink: func(u effort.Usage) { got = append(got, u.Resolved); require.Equal(t, 3, u.Reasoning) }}
	out, err := rv.Review(t.Context(), "brief")
	require.NoError(t, err)
	v, err := ParseVerdict(out)
	require.NoError(t, err, "the structured answer is read as the verdict, though the text output was empty")
	require.Equal(t, "fail", v.Verdict)
	require.Len(t, v.Blocking, 1)
	require.Equal(t, []string{"deepseek/deepseek-v4-pro-0813"}, got)
	passed, err := os.ReadFile(args)
	require.NoError(t, err)
	require.Contains(t, string(passed), "--response-schema")
}

func TestReview_AnOlderEngineStillGivesItsVerdictAsText(t *testing.T) {
	result, err := json.Marshal(map[string]any{"output": "```json\n" + pass + "\n```", "steps": 1})
	require.NoError(t, err)
	// Empryo 3 ignores --response-schema with a warning and answers in text, as here.
	bin, _ := fakeEmpryo(t, string(result))
	out, err := EmpryoReviewer{Bin: bin, Model: "m", Dir: t.TempDir(), Tier: TierSmall}.Review(t.Context(), "brief")
	require.NoError(t, err)
	v, err := ParseVerdict(out)
	require.NoError(t, err)
	require.Equal(t, "pass", v.Verdict, "without a structured answer the verdict is read from the text")
}

func TestAsk_NeverSendsTheVerdictSchema(t *testing.T) {
	bin, args := fakeEmpryo(t, `{"output":"a test","steps":1,"tokens":{}}`)
	out, err := EmpryoReviewer{Bin: bin, Model: "m", Dir: t.TempDir(), Tier: TierSmall}.Ask(t.Context(), "write a test")
	require.NoError(t, err)
	require.Equal(t, "a test", out)
	passed, err := os.ReadFile(args)
	require.NoError(t, err)
	require.NotContains(t, string(passed), "--response-schema")
}

func TestResolutions(t *testing.T) {
	r := Resolutions{Dir: t.TempDir()}
	now := time.Now()
	require.Empty(t, r.Load(now))
	r.Save(map[string]string{"deepseek-v4-pro": "deepseek/deepseek-v4-pro-0813"}, now)
	r.Save(map[string]string{"sonnet": "subscriptions/claude-sonnet-5-5"}, now)
	require.Equal(t, map[string]string{"deepseek-v4-pro": "deepseek/deepseek-v4-pro-0813", "sonnet": "subscriptions/claude-sonnet-5-5"}, r.Load(now))
	require.Empty(t, r.Load(now.Add(cacheTTL+time.Hour)), "an old resolution is forgotten")
}
