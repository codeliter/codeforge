package src

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/review"
)

func TestSuggestDecision_SaysWhyItIsStricterThanTheReviewer(t *testing.T) {
	t.Cleanup(func() { reviewDecisionNote = "" })
	approve := "suggestion: a.go:1 — use x\n\nLooks good, approving.\n\nDecision: Approve"

	d, display := suggestDecision(approve, "", false)
	require.Equal(t, review.DecisionApprove, d)
	require.NotContains(t, display, "Decision:")
	require.Empty(t, reviewDecisionNote, "nothing to explain when it agrees")

	d, _ = suggestDecision("issue (blocking): a.go:1 — drops data\n\nApproving.\n\nDecision: Approve", "", false)
	require.Equal(t, review.DecisionRequestChanges, d)
	require.Equal(t, "the reviewer wrote Approve, but it marks a finding blocking", reviewDecisionNote)

	d, _ = suggestDecision(approve, "", true)
	require.Equal(t, review.DecisionRequestChanges, d)
	require.Contains(t, reviewDecisionNote, "a blocking thread from your earlier review is still open")

	d, _ = suggestDecision(approve, "issue (blocking): b.go:9 — leaks the token", false)
	require.Equal(t, review.DecisionRequestChanges, d)
	require.Contains(t, reviewDecisionNote, "a blocker another reviewer found still stands")

	d, _ = suggestDecision("suggestion: a.go:1 — use x\n\nDecision: Comment", "", true)
	require.Equal(t, review.DecisionComment, d, "an open thread only stops an approval")
	require.Empty(t, reviewDecisionNote)

	d, _ = suggestDecision("issue (blocking): a.go:1 — drops data\n\nDecision: Comment", "", false)
	require.Equal(t, review.DecisionRequestChanges, d)
	require.Equal(t, "the reviewer wrote Comment, but it marks a finding blocking", reviewDecisionNote, "a Comment made stricter says so too")
}

func TestReviewView_ShowsWhyTheSuggestionDiffers(t *testing.T) {
	t.Cleanup(func() { reviewDecisionNote = "" })
	text := "issue (blocking): a.go:1 — drops data\n\nApproving.\n\nDecision: Approve"
	d, display := suggestDecision(text, "", false)
	a := reviewView(codeStyle{width: 100}, nil, display, "", d, reviewRound{}, nil, true)
	require.Contains(t, a.Intro, "Suggested: Request changes.")
	require.Contains(t, a.Intro, "The reviewer wrote Approve, but it marks a finding blocking. The final comment may still read that way")
	p := previewView(review.Preview{Body: display}, d, codeStyle{width: 100}, nil)
	require.Contains(t, p.Intro, "(suggested: Request changes). The reviewer wrote Approve, but it marks a finding blocking.")
	found := false
	for _, it := range a.Items {
		if strings.Contains(it.Title, finalCommentTitle) {
			found = true
			require.Equal(t, "suggested: Request changes · the reviewer wrote Approve, but it marks a finding blocking", it.Summary)
		}
	}
	require.True(t, found)
}
