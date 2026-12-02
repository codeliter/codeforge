//nolint:err113 // dynamic error messages are okay in tests
package src

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/forms"
	"github.com/codeliter/codeforge/src/review"
)

const navReview = "- praise: util_test.go:2 — a good test.\n" +
	"- suggestion (non-blocking): a.go:3 — `strings.Cut` reads better here.\n" +
	"- issue (blocking): b.go:4 — `helper` loses the error.\n" +
	"\nClose. See #12.\n\nDecision: Request changes"

// navFiles is the code navReview is about: b.go's caller uses a.go's helper.
var navFiles = map[string]string{
	"a.go":         "package p; import \"strings\"\n\nfunc helper(s string) string {\n\tbefore, _, _ := strings.Cut(s, \"=\")\n\treturn before\n}\n",
	"b.go":         "package p\n\nfunc caller() string {\n\treturn helper(\"a=b\")\n}\n" + strings.Repeat("\n// filler\n", 30) + "\nfunc far() int {\n\treturn 7\n}\n",
	"util_test.go": "package p\n\nfunc TestHelper() {}\n",
}

// grepRunner answers git grep for the name out is about with fixed lines, and records what it was asked.
type grepRunner struct {
	name, out string
	calls     [][]string
}

func (g *grepRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	g.calls = append(g.calls, append([]string{name}, args...))
	if g.out == "" || !slices.Contains(args, g.name) {
		return nil, errors.New("exit status 1")
	}
	return []byte(g.out), nil
}

func navReader(root string) *codeReader {
	return &codeReader{
		read: func(f string) (string, bool) { c, ok := navFiles[f]; return c, ok },
		path: func(f string) string { return f },
		root: root,
	}
}

func navView(t *testing.T, ctx context.Context, r *codeReader) forms.Accordion {
	t.Helper()
	st := codeStyle{width: 100}
	a := reviewView(st, r.source(ctx, st), navReview, "", review.DecisionRequestChanges, reviewRound{}, nil, true)
	enrichReview(ctx, &a, navReview, st, r, nil)
	return a
}

func withGrep(t *testing.T, name, out string) *grepRunner {
	t.Helper()
	g := &grepRunner{name: name, out: out}
	old := codeRunner
	codeRunner = g
	t.Cleanup(func() { codeRunner = old })
	return g
}

func titles(a forms.Accordion) []string {
	var out []string
	for _, s := range a.Items {
		out = append(out, s.Title)
	}
	return out
}

func TestEnrichReview_OrdersFilesAndSaysWhereEachFindingIs(t *testing.T) {
	g := withGrep(t, "helper", "a.go\x003\x00func helper(s string) string {\nb.go\x004\x00\treturn helper(\"a=b\")\n")
	d := &review.Display{}
	d.Local()
	d.SetDiff("--- a/b.go\n+++ b/b.go\n@@ -3,0 +4 @@\n+\treturn helper(\"a=b\")\n@@ -66,0 +68 @@\n+\treturn 7\n")
	a := navView(t, review.WithDisplay(t.Context(), d), navReader("/repo"))

	require.Equal(t, []string{"Map", "b.go", "a.go", "util_test.go", finalCommentTitle}, titles(a), "what blocks first, tests last, the map above them")
	require.Contains(t, a.Intro, orderNote)
	require.Equal(t, "/repo", a.Root)
	require.Equal(t, explainQuestion, a.Explain)
	require.Contains(t, a.Items[0].Body, "caller")
	require.Contains(t, a.Items[0].Body, "helper", "b.go's caller uses a.go's helper")

	blocker := a.Items[1].Notes[0]
	require.True(t, blocker.Blocking)
	require.Equal(t, "b.go", blocker.Path)
	require.Equal(t, 4, blocker.Line)
	require.Equal(t, "file:///repo/b.go", blocker.Link)
	require.Equal(t, "file:///repo/b.go", a.Items[1].Link)
	uses := moreOf(t, blocker, keyUses)
	require.False(t, uses.Swap)
	require.Contains(t, uses.Body, "Line 4 is new in the change under review.")
	require.Contains(t, uses.Body, "caller, declared at b.go:3, is named nowhere else in the repository.")
	whole := moreOf(t, blocker, keyWholeChange)
	require.True(t, whole.Swap, "the file's changes take the finding's place")
	require.Contains(t, whole.Body, "return 7", "the change far from the finding is shown too")
	require.NotContains(t, blocker.Body, "return 7")
	require.Contains(t, moreOf(t, blocker, keyMoreCode).Body, "// filler")

	suggestion := a.Items[2].Notes[0]
	require.False(t, suggestion.Blocking)
	uses = moreOf(t, suggestion, keyUses)
	require.Contains(t, uses.Body, "helper, declared at a.go:3, is named in 1 other place:")
	require.Contains(t, uses.Body, "+ b.go:4  return helper(\"a=b\")", "a use the change itself wrote is marked")
	require.Contains(t, uses.Body, "Docs: https://pkg.go.dev/strings#Cut")
	require.NotContains(t, uses.Body, "a.go:3  func helper", "the declaration is not a use of itself")
	require.Contains(t, g.calls, []string{"git", "-C", "/repo", "grep", "-n", "-z", "-I", "-w", "-F", "-e", "caller", "--"})

	final := a.Items[4].Notes[0]
	require.Empty(t, final.More)
	require.Empty(t, final.Path)
}

func moreOf(t *testing.T, n forms.Note, key string) forms.More {
	t.Helper()
	for _, m := range n.More {
		if m.Key == key {
			return m
		}
	}
	require.Failf(t, "no such key", "%s offers no %q: %+v", n.Label, key, n.More)
	return forms.More{}
}

func TestEnrichReview_APROnGitHubLinksToItsHeadCommit(t *testing.T) {
	withGrep(t, "", "")
	d := &review.Display{}
	d.PR("", "acme/app", "abc123")
	a := navView(t, review.WithDisplay(t.Context(), d), navReader(""))
	blocker := a.Items[1].Notes[0]
	require.Equal(t, "https://github.com/acme/app/blob/abc123/b.go#L4", blocker.Link)
	require.Empty(t, blocker.Path, "nothing to open in an editor: the code is not in this checkout")
	for _, m := range blocker.More {
		require.NotContains(t, m.Body, "is named", "a repository that is not here is not searched")
	}
	require.Empty(t, placeLink("", review.Source{Repo: "acme/app\x1b]8;;x", SHA: "abc"}, "a.go", 1), "a repository name that is not one gives no link")
}

func TestEnrichReview_WithoutCodeKeepsWhatNeedsNone(t *testing.T) {
	a := navView(t, t.Context(), nil)
	require.Equal(t, []string{"b.go", "a.go", "util_test.go", finalCommentTitle}, titles(a))
	require.True(t, a.Items[0].Notes[0].Blocking)
	require.Empty(t, a.Items[0].Notes[0].More)
	require.Empty(t, a.Root)
}

func TestReviewViewState_SurvivesADeletedFinding(t *testing.T) {
	s := &reviewViewState{}
	s.keep(forms.Shown{Key: forms.KeySend, Focus: "f2", Viewed: []string{"f1", "f2", finalNoteID}}, navReview)
	// The first finding is gone, so the others are renumbered.
	shorter := strings.Join(strings.Split(navReview, "\n")[1:], "\n")
	a := reviewView(codeStyle{width: 100}, nil, shorter, "", review.DecisionRequestChanges, reviewRound{}, nil, true)
	s.apply(&a, shorter)
	require.Equal(t, "f1", a.Focus, "the same finding, under its new number")
	require.ElementsMatch(t, []string{"f0", "f1", finalNoteID}, a.Viewed)

	before := *s
	s.keep(forms.Shown{}, shorter)
	require.Equal(t, before.focusKey, s.focusKey, "a view that answered nothing changes nothing")
}

func TestLabelRankAndTestFile(t *testing.T) {
	require.True(t, blockingLabel("issue (blocking)"))
	require.True(t, blockingLabel("issue"))
	require.False(t, blockingLabel("issue (non-blocking)"))
	require.False(t, blockingLabel("suggestion"))
	require.Equal(t, []int{0, 1, 1, 2}, []int{labelRank("todo (blocking)"), labelRank("question"), labelRank("issue (non-blocking)"), labelRank("praise")})
	for _, p := range []string{"a_test.go", "src/app.test.ts", "x/app.spec.js", "tests/test_app.py", "pkg/__tests__/a.js"} {
		require.True(t, testFile(p), p)
	}
	require.False(t, testFile("src/contest.go"))
}

func TestOutlineWidth(t *testing.T) {
	require.Zero(t, outlineWidth(codeStyle{width: 200}), "not on a terminal")
	require.Zero(t, outlineWidth(codeStyle{width: 120, wrap: true}), "too narrow for both")
}

func TestCodeSnippetFocus_ExtraShowsMoreAround(t *testing.T) {
	var b strings.Builder
	for i := range 80 {
		b.WriteString("line" + string(rune('a'+i%26)) + "\n")
	}
	st := codeStyle{width: 80}
	near := codeSnippetFocus(b.String(), "notes.txt", focus{Line: 40}, st)
	far := codeSnippetFocus(b.String(), "notes.txt", focus{Line: 40, Extra: moreContext}, st)
	require.Greater(t, strings.Count(far, "\n"), strings.Count(near, "\n")+2*moreContext-1)
}
