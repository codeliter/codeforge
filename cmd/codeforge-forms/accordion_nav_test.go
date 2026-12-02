package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/forms"
)

// navAccordion is a review of two files and a final comment, with what a finding can show on a key.
func navAccordion() *accordion {
	m := newAccordion(forms.Accordion{
		Root: "/repo", Explain: "Explain it.", Outline: 30,
		Items: []forms.Section{
			{Title: "a.go", Open: true, Link: "https://example.com/a.go", Notes: []forms.Note{
				{ID: "f0", Body: "\x1b[1ma.go:3\x1b[0m\n- nitpick: a.go:3 wrap it", Raw: "nitpick: a.go:3 — wrap it", Label: "a.go:3", Path: "a.go", Line: 3,
					Link: "https://example.com/a.go#L3", More: []forms.More{
						{Key: "+", Label: "more code", Body: "the whole function\n- nitpick: a.go:3 wrap it", Swap: true},
						{Key: "R", Label: "uses", Body: "Used in b.go:7"},
					}},
				{ID: "f1", Body: "- issue (blocking): a.go:9 the Retry loop never ends", Raw: "issue (blocking): a.go:9 — the Retry loop never ends", Label: "a.go:9", Blocking: true},
			}},
			{Title: "b.go", Notes: []forms.Note{{ID: "f2", Body: "- issue (blocking): b.go:7 retry is unbounded", Label: "b.go:7", Blocking: true, Link: "https://example.com/b.go#L7"}}},
			{Title: "Final comment", Body: "Close, but the retry must stop."},
		},
		Keys:  []forms.Action{{Key: "1", Label: "post as Approve", Keeps: true}},
		Edits: true,
	})
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 30})
	return m
}

func TestInjectAndMarked(t *testing.T) {
	require.Equal(t, "a[bc]d", inject("abcd", 1, 3, "[", "]"))
	require.Equal(t, "\x1b[1ma[b\x1b[0m[c]d", inject("\x1b[1mab\x1b[0mcd", 1, 3, "[", "]"), "a reset inside does not end it early")
	require.Equal(t, "abcd", inject("abcd", 2, 2, "[", "]"))
	got := marked("\x1b[2mThe Retry\x1b[0m loop, retry", "retry")
	require.Equal(t, "The Retry loop, retry", ansi.Strip(got), "nothing the reader sees changes")
	require.Equal(t, 2, strings.Count(got, matchOff), "every match, whatever its case")
	require.Equal(t, "no match", marked("no match", "retry"))
	require.Equal(t, "İ "+matchOn+"x"+matchOff, marked("İ x", "x"), "a character that lowers to two is still one")
	require.Equal(t, "détour: le "+matchOn+"café"+matchOff+" fermé", marked("détour: le café fermé", "café"), "characters of several bytes are counted as one")
}

func TestAccordion_SearchOpensWhatMatchesAndStepsThroughIt(t *testing.T) {
	m := navAccordion()
	m.key("/")
	require.Contains(t, view(m), "┌─ / Search ─")
	require.Contains(t, view(m), "⏎ find  ·  esc cancel")
	typeText(m, "Retry")
	require.False(t, m.typing)
	require.Empty(t, m.changes, "a search marks no change")
	require.True(t, m.open[1] && m.open[2], "every section with a match opens")
	require.Equal(t, 0, m.cursor)
	require.Equal(t, 1, m.sub, "the cursor is on the finding that holds the first match")
	require.Contains(t, view(m), "n/N 1/3 \"retry\"")
	require.Contains(t, m.View(), matchOn+"Retry"+matchOff)
	m.key("n")
	require.Equal(t, 1, m.cursor)
	m.key("n")
	require.Equal(t, 2, m.cursor)
	m.key("n")
	require.Equal(t, 0, m.cursor, "past the last match is the first again")
	m.key("N")
	require.Equal(t, 2, m.cursor)
	require.Nil(t, m.key("esc"), "esc clears the search before it leaves the view")
	require.Empty(t, m.query)
	require.NotContains(t, m.View(), matchOn)
	m.key("n")
	require.Contains(t, view(m), "No search yet")

	m.key("/")
	typeText(m, "nowhere")
	require.Contains(t, view(m), "Nothing here says \"nowhere\".")
}

func TestAccordion_SearchWorksWithoutEdits(t *testing.T) {
	m := testAccordion()
	m.key("/")
	typeText(m, "issue body")
	require.True(t, m.open[0])
	require.Contains(t, view(m), "issue body")
	require.Contains(t, view(m), "n/N 1/1")
	require.Len(t, m.footer(m.layout()), m.footerHeight())
}

func TestAccordion_JumpsBetweenFindingsFilesAndBlockers(t *testing.T) {
	m := navAccordion()
	m.key("]")
	require.Equal(t, []int{0, 1}, []int{m.cursor, m.sub})
	m.key("]")
	require.Equal(t, []int{1, 0}, []int{m.cursor, m.sub})
	require.True(t, m.open[1], "the next finding's file opens")
	m.key("]")
	require.Contains(t, view(m), "No finding that way.")
	m.key("[")
	require.Equal(t, []int{0, 1}, []int{m.cursor, m.sub})
	m.key("}")
	require.Equal(t, []int{1, -1}, []int{m.cursor, m.sub})
	m.key("{")
	require.Equal(t, []int{0, -1}, []int{m.cursor, m.sub})
	m.key("B")
	require.Equal(t, []int{0, 1}, []int{m.cursor, m.sub})
	m.key("B")
	require.Equal(t, []int{1, 0}, []int{m.cursor, m.sub})
	m.key("B")
	require.Equal(t, []int{0, 1}, []int{m.cursor, m.sub}, "around the end")
}

func TestAccordion_AFindingShowsMoreOnItsKeys(t *testing.T) {
	m := navAccordion()
	require.Contains(t, view(m), "? ask  ·  E explain  ·  / search", "a narrow line keeps what fits; H lists the rest")
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	m.key("t")
	require.Contains(t, view(m), "+ more code  ·  R uses  ·  o open")
	m.key("+")
	require.Contains(t, view(m), "the whole function")
	require.NotContains(t, view(m), "\n  ▌ a.go:3\n", "it takes the body's place")
	m.key("R")
	require.Contains(t, view(m), "Used in b.go:7", "and this one goes under it")
	m.key("+")
	m.key("R")
	require.NotContains(t, view(m), "the whole function")
	require.NotContains(t, view(m), "Used in b.go:7")
	m.key("down")
	require.Nil(t, m.key("+"), "a finding without it ignores the key")
}

func TestAccordion_ReadMarksAreKeptAndAnswered(t *testing.T) {
	m := navAccordion()
	m.key("r")
	require.Contains(t, view(m), "✓ read")
	require.Contains(t, view(m), "✓ 1/2 read")
	require.Contains(t, view(m), "1/3 read")
	m.key("up")
	m.key("r")
	require.Equal(t, []string{"f0", "f1"}, m.viewedIDs(), "a file's row marks all its findings")
	m.key("r")
	require.Empty(t, m.viewedIDs(), "and again, none")

	again := newAccordion(forms.Accordion{Edits: true, Focus: "f2", Viewed: []string{"f2"}, Items: navAccordion().a.Items})
	require.Equal(t, []int{1, 0}, []int{again.cursor, again.sub}, "it opens where the user left it")
	require.True(t, again.open[1])
	require.Equal(t, []string{"f2"}, again.viewedIDs())
}

func TestAccordion_OpensTheCodeInTheEditorOrTheLink(t *testing.T) {
	require.Equal(t, []string{"nvim", "+3", "/repo/a.go"}, editorArgs([]string{"nvim"}, "/repo/a.go", 3))
	require.Equal(t, []string{"code", "-w", "--goto", "/repo/a.go:3"}, editorArgs([]string{"code", "-w"}, "/repo/a.go", 3))
	require.Equal(t, []string{"/usr/bin/hx", "/repo/a.go:3"}, editorArgs([]string{"/usr/bin/hx"}, "/repo/a.go", 3))
	require.Equal(t, []string{"goland", "--line", "3", "/repo/a.go"}, editorArgs([]string{"goland"}, "/repo/a.go", 3))
	require.Equal(t, []string{"vi", "/repo/a.go"}, editorArgs([]string{"vi"}, "/repo/a.go", 0))

	var opened []string
	old := openLink
	openLink = func(link string) error { opened = append(opened, link); return nil }
	t.Cleanup(func() { openLink = old })
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	m := navAccordion()
	m.a.Root = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(m.a.Root, "a.go"), []byte("package a\n"), 0o600))
	require.NoError(t, os.Symlink("/etc/hosts", filepath.Join(m.a.Root, "out.go")))
	require.Nil(t, m.key("o"))
	require.Equal(t, []string{"https://example.com/a.go#L3"}, opened, "with no editor set, the link opens")
	t.Setenv("EDITOR", "true")
	require.NotNil(t, m.key("o"), "with one, the editor runs")
	m.key("down")
	require.Nil(t, m.key("o"))
	require.Contains(t, view(m), "Nothing to open")
	m.a.Items[0].Notes[0].Link = ""
	t.Setenv("EDITOR", "")
	m.key("up")
	m.key("o")
	require.Contains(t, view(m), "Set $EDITOR to open a.go from here.")
	t.Setenv("EDITOR", "true")
	m.a.Items[0].Notes[0].Path = "out.go"
	require.Nil(t, m.key("o"), "a link in the checkout that leads out of it is not opened")
	require.Contains(t, view(m), "out.go is not a file in this checkout.")
	require.Empty(t, m.fileOf(forms.Note{Path: "../a.go"}))
}

func TestAccordion_PlacesAreLinks(t *testing.T) {
	m := navAccordion()
	raw := m.View()
	require.Contains(t, raw, linkOpen+"https://example.com/a.go#L3"+linkEnd, "a finding's place leads to its code")
	require.Contains(t, raw, linkOpen+"https://example.com/a.go"+linkEnd, "and a file's row to the file")
	require.Equal(t, strings.Count(raw, linkOpen+"https"), strings.Count(raw, linkShut), "every link is closed")
	require.Empty(t, safeLink("https://x\x1b]8;;evil"), "a link with a control character in it is not written")
	m.Update(tea.WindowSizeMsg{Width: 12, Height: 30})
	for _, l := range strings.Split(m.View(), "\n") {
		if strings.Contains(l, linkOpen+"https") {
			require.Equal(t, 1, strings.Count(l, linkShut), "a link cut at the edge is still closed: %q", l)
		}
	}
}

func TestAccordion_ExplainSendsTheQuestionAtOnce(t *testing.T) {
	m := navAccordion()
	require.Contains(t, view(m), "E explain")
	require.NotNil(t, m.key("E"))
	require.Equal(t, forms.KeySend, m.pressed)
	require.Equal(t, []forms.Change{{Kind: forms.ChangeAsk, Note: "f0", Text: "Explain it."}}, m.changes)

	m = navAccordion()
	m.key("up")
	require.Nil(t, m.key("E"))
	require.Contains(t, view(m), "Move to a finding first")
	m.a.Explain = ""
	m.key("down")
	require.Nil(t, m.key("E"))
	require.NotContains(t, view(m), "E explain")
}

func TestAccordion_HShowsEveryKey(t *testing.T) {
	m := navAccordion()
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	m.key("H")
	v := view(m)
	for _, want := range []string{"Keys", "Move", "the next blocking finding", "search the text", "more code; again puts it away", "ask about the whole review", "post as Approve", "leave"} {
		require.Contains(t, v, want)
	}
	require.NotContains(t, v, "nitpick", "the list takes the review's place")
	require.Len(t, m.footer(m.layout()), m.footerHeight())
	m.key("x")
	require.False(t, m.help, "any key closes it")
	require.Empty(t, m.changes, "and does nothing else")
	require.Contains(t, view(m), "nitpick")
}

func TestAccordion_TheOutlineIsBesideTheReviewWhenThereIsRoom(t *testing.T) {
	m := navAccordion()
	require.Zero(t, m.paneWidth(), "90 columns hold no outline")
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	require.Equal(t, 30, m.paneWidth())
	lines := strings.Split(view(m), "\n")
	require.Contains(t, lines[0], " │ ")
	require.True(t, strings.HasPrefix(lines[0], " a.go"), "%q", lines[0])
	require.Contains(t, lines[1], "▌ · :3 nitpick:", "the cursor's finding, by its line")
	require.Contains(t, lines[2], "● :9 issue (blocking):", "a blocking finding stands apart")
	require.Contains(t, lines[4], "● :7 issue (blocking):", "a closed file's findings are listed too")
	for _, l := range lines[:20] {
		require.LessOrEqual(t, ansi.StringWidth(l), 140)
	}
	// A click on the outline goes there.
	m.Update(tea.MouseMsg{X: 5, Y: 4, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	require.Equal(t, []int{1, 0}, []int{m.cursor, m.sub})
	require.True(t, m.open[1])
	m.key("t")
	require.Zero(t, m.paneWidth())
	require.NotContains(t, strings.Split(view(m), "\n")[0], " │ ")
}

func TestAccordion_TheCallersKeysAreNeverTaken(t *testing.T) {
	m := newAccordion(forms.Accordion{Items: []forms.Section{{Title: "a"}}, Keys: []forms.Action{{Key: "r", Label: "retry"}, {Key: "o", Label: "other"}}})
	require.NotNil(t, m.key("r"))
	require.Equal(t, "r", m.pressed)
}
