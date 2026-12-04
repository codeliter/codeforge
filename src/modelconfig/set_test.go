package modelconfig

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/forms"
)

func TestValidateSet_OneModelHoweverItIsWritten(t *testing.T) {
	require.ErrorIs(t, validateSet(config.Config{Model: "claude-opus-5-5", Review: config.ReviewConfig{Model: "subscriptions/claude-opus-5-5"}}), config.ErrReviewerIsCoder)
	require.ErrorIs(t, validateSet(config.Config{Model: "a/coder", Review: config.ReviewConfig{Model: "x/deepseek-v4-pro", SecondOpinion: []string{"y/deepseek-v4-pro"}}}),
		config.ErrSecondOpinionIsReviewer)
	require.NoError(t, validateSet(config.Config{Model: "claude-opus-5-5", Review: config.ReviewConfig{Model: "opencode-go/deepseek-v4-pro"}}))
}

func TestSuggestionsFor_KeepTheReviewerIndependent(t *testing.T) {
	catalog := []string{"s/claude-opus-5-5", "s/claude-sonnet-5-5", "o/glm-5.3", "o/deepseek-v4-pro"}
	cfg := config.Config{Model: "s/claude-opus-5-5", Review: config.ReviewConfig{Model: "s/claude-sonnet-5-5"}}
	got := suggestionsFor(catalog, cfg, "review.model")
	require.Equal(t, []string{"o/glm-5.3"}, got, "not the coder's family")

	field := suggestFirst(forms.Field{Options: []forms.Option{{Label: "a", Value: "s/claude-sonnet-5-5"}, {Label: "glm-5.3", Value: "o/glm-5.3"}}}, got)
	require.Equal(t, "o/glm-5.3", field.Options[0].Value, "suggestions first")
	require.Equal(t, "Suggested", field.Options[0].Group)
	require.Contains(t, field.Options[0].Label, "(suggested)")
	require.Equal(t, "o/glm-5.3", field.Value, "Enter takes the suggestion when nothing is chosen yet")
}

// fakeSet answers the picker's questions in order and records each.
func fakeSet(t *testing.T, answers ...forms.Answer) *[]forms.Field {
	t.Helper()
	var asked []forms.Field
	oldAsk, oldCat, oldCtx := setAsk, setCatalog, setContexts
	setAsk = func(_ string, f forms.Field) (forms.Answer, error) {
		asked = append(asked, f)
		if len(asked) > len(answers) {
			return forms.Answer{}, forms.ErrAborted
		}
		return answers[len(asked)-1], nil
	}
	setCatalog = func(context.Context, string) ([]string, error) {
		return []string{"s/claude-opus-5-5", "s/claude-sonnet-5-5", "o/glm-5.3", "o/deepseek-v4-pro"}, nil
	}
	setContexts = func(context.Context, string) map[string]string { return nil }
	t.Cleanup(func() { setAsk, setCatalog, setContexts = oldAsk, oldCat, oldCtx })
	return &asked
}

func TestModelsSetInteractive_ARefusedPickIsAskedAgainWithWhy(t *testing.T) {
	home := t.TempDir()
	cfg := config.Config{Model: "s/claude-opus-5-5", Review: config.ReviewConfig{Model: "o/glm-5.3"}}
	asked := fakeSet(t, forms.Answer{Value: "review.model"}, forms.Answer{Value: "s/claude-opus-5-5"}, forms.Answer{Value: "o/deepseek-v4-pro"})
	require.NoError(t, runModelsSetInteractive(t.Context(), home, "", cfg, nil))
	require.Len(t, *asked, 3, "the role, the refused model, the model again")
	require.Contains(t, (*asked)[2].Description, "Not saved:", "the second ask says why")
	saved, err := config.ReadFile(home)
	require.NoError(t, err)
	require.Equal(t, "o/deepseek-v4-pro", saved.Review.Model)
}

func TestModelsSetInteractive_EscWritesNothing(t *testing.T) {
	home := t.TempDir()
	fakeSet(t)
	require.NoError(t, runModelsSetInteractive(t.Context(), home, "", config.Config{Model: "s/claude-opus-5-5"}, []string{"review.model"}))
	_, err := os.Stat(filepath.Join(config.Dir(home), "config.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)
}
