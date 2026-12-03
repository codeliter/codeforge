package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/forms"
)

func testAccordion() *accordion {
	m := newAccordion(forms.Accordion{
		Intro: "Intro line.",
		Items: []forms.Section{{Title: "a.go", Summary: "1 issue", Body: "issue body"}, {Title: "b.go", Summary: "2 suggestions", Body: strings.Repeat("line\n", 40)}},
		Outro: "3 steps",
		Keys:  []forms.Action{{Key: "p", Label: "post on the PR"}, {Key: "c", Label: "chat"}},
	})
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 12})
	return m
}

// view is what the user reads, colours removed.
func view(m *accordion) string { return ansi.Strip(m.View()) }

func TestAccordion_StartsClosedAndOpensOnEnter(t *testing.T) {
	m := testAccordion()
	v := view(m)
	require.Contains(t, v, "Intro line.")
	require.Contains(t, v, "▸ a.go")
	require.Contains(t, v, "1 issue")
	require.NotContains(t, v, "issue body", "sections start closed")
	require.Contains(t, v, "p post on the PR · c chat")

	m.key("enter")
	require.Contains(t, view(m), "▾ a.go")
	require.Contains(t, view(m), "    issue body")
	m.key("enter")
	require.NotContains(t, view(m), "issue body", "enter closes it again")
}

func TestAccordion_MovesScrollsAndOpensAll(t *testing.T) {
	m := testAccordion()
	m.key("down")
	require.Equal(t, 1, m.cursor)
	m.key("down")
	require.Equal(t, 1, m.cursor, "the cursor stops at the last section")
	m.key("a")
	require.True(t, m.open[0] && m.open[1])
	m.key("pgdown")
	require.Positive(t, m.offset, "a long open section scrolls")
	require.Contains(t, view(m), "%", "the position shows when the view is longer than the screen")
	m.key("a")
	require.False(t, m.open[0] || m.open[1], "a closes all when all are open")
	m.key("home")
	require.Equal(t, 0, m.cursor)
	require.Equal(t, 0, m.offset)
}

// click presses the left button on screen row y.
func click(m *accordion, y int) {
	m.Update(tea.MouseMsg{X: 4, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
}

func TestAccordion_AClickOnARowOpensAndClosesIt(t *testing.T) {
	m := testAccordion()
	// Rows: 0 intro, 1 blank, 2 a.go, 3 b.go.
	click(m, 3)
	require.Equal(t, 1, m.cursor, "the clicked row takes the cursor")
	require.True(t, m.open[1])
	require.Contains(t, view(m), "▾ b.go")
	click(m, 3)
	require.False(t, m.open[1], "a second click closes it")

	click(m, 0)
	require.False(t, m.open[0] || m.open[1], "a click off a row does nothing")
	click(m, 2)
	require.True(t, m.open[0])
	require.Equal(t, 0, m.cursor)
	m.Update(tea.MouseMsg{Y: 2, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft})
	require.True(t, m.open[0], "only the press counts, so one click toggles once")
}

func TestAccordion_AClickOnATargetGoesToItsNote(t *testing.T) {
	m := newAccordion(forms.Accordion{Edits: true, Items: []forms.Section{
		{Title: "Map", Open: true, Body: "   ●\n(2) helper", Targets: []forms.Target{
			{Line: 0, From: 3, To: 4, Note: "f1"}, {Line: 1, From: 0, To: 10, Note: "f1"}, {Line: 1, From: 0, To: 3, Note: "gone"},
		}},
		{Title: "a.go", Notes: []forms.Note{{ID: "f0", Body: "- nitpick: a.go:1 x"}, {ID: "f1", Body: "- issue: a.go:9 y"}}},
	}})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.cursor, m.sub, m.open[1] = 0, -1, false
	// Rows: 0 Map, 1 the dot, 2 the name.
	indent := len(bodyIndent)
	clickAt(m, indent+2, 1)
	require.Equal(t, 0, m.cursor, "beside the dot is nothing to click")
	require.False(t, m.open[1])

	clickAt(m, indent+3, 1)
	require.Equal(t, 1, m.cursor, "the dot leads to its finding, opening its file")
	require.Equal(t, 1, m.sub)
	require.True(t, m.open[1])

	m.cursor, m.sub = 0, -1
	clickAt(m, indent+5, 2)
	require.Equal(t, 1, m.cursor, "and so does the name, past a target whose note the view does not hold")
	require.Equal(t, 1, m.sub)
}

func TestAccordion_TheWheelScrollsWithoutSnappingBack(t *testing.T) {
	m := testAccordion()
	m.key("a")
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	require.Equal(t, 2*wheelLines, m.offset, "the cursor's row may leave the screen while reading")
	m.key("pgdown")
	require.Greater(t, m.offset, 2*wheelLines)
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	before := m.offset
	m.key("down")
	require.NotEqual(t, before, m.offset, "moving the cursor brings its row back into view")
}

func TestAccordion_KeysThatEnd(t *testing.T) {
	m := testAccordion()
	require.NotNil(t, m.key("q"))
	require.Empty(t, m.pressed)
	for _, k := range []string{"p", "c"} {
		m = testAccordion()
		require.NotNil(t, m.key(k))
		require.Equal(t, k, m.pressed)
	}
	m = testAccordion()
	require.NotNil(t, m.key("ctrl+c"))
	require.True(t, m.aborted)
	require.Nil(t, testAccordion().key("x"), "other keys do nothing")
}

// editAccordion is a review view where the user can mark changes: one file with two findings, then the final comment.
func editAccordion() *accordion {
	m := newAccordion(forms.Accordion{
		Items: []forms.Section{
			{Title: "a.go", Summary: "1 issue · 1 nitpick", Open: true, Notes: []forms.Note{
				{ID: "f0", Body: "- issue (blocking): a.go:3 samples everything", Raw: "issue (blocking): a.go:3 — samples everything", Label: "a.go:3"},
				{ID: "f1", Body: "- nitpick: a.go:9 wrap it", Raw: "nitpick: a.go:9 — wrap it", Label: "a.go:9"},
			}},
			{Title: "Final comment", Body: "Close."},
		},
		Keys:  []forms.Action{{Key: "1", Label: "post as Approve", Keeps: true}, {Key: "c", Label: "chat about it"}},
		Edits: true,
	})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return m
}

// typeText types s into the open input and presses Enter.
func typeText(m *accordion, s string) {
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
}

func TestAccordion_TheCursorStopsOnEachFinding(t *testing.T) {
	m := editAccordion()
	require.Equal(t, 0, m.sub, "the cursor starts on the first finding, so e, x and ? work at once")
	require.Contains(t, view(m), "e edit  ·  x delete  ·  ? ask  ·  / search  ·  p post  ·  H keys  ·  q quit")
	require.Contains(t, view(m), "  ▌ - issue (blocking): a.go:3", "the picked finding is marked")
	m.key("up")
	require.Equal(t, -1, m.sub)
	require.Contains(t, view(m), "▌ ▾ a.go", "a file's row takes the same bar")
	require.Contains(t, view(m), "⏎ close  ·  ? ask  ·  / search  ·  p post  ·  H keys  ·  q quit", "on a file's row")
	m.key("down")
	m.key("down")
	require.Equal(t, 1, m.sub)
	m.key("down")
	require.Equal(t, 1, m.cursor, "past the last finding is the next section")
	require.Equal(t, -1, m.sub)
	m.key("up")
	require.Equal(t, 0, m.cursor)
	require.Equal(t, 1, m.sub, "up from a section lands on the last finding above")
	require.NotContains(t, view(m), "Approve", "the ways to finish wait behind p")
	m.key("p")
	require.Contains(t, view(m), "Post as\n  1 Approve\n  c chat about it\n  esc back")
	m.key("esc")
	require.False(t, m.picking)
	m.key("p")
	require.NotNil(t, m.key("1"))
	require.Equal(t, "1", m.pressed)
}

func TestAccordion_ChangesAreMarkedAndSentAtOnce(t *testing.T) {
	m := editAccordion()
	m.key("e")
	require.True(t, m.typing)
	require.Equal(t, "issue (blocking): a.go:3 — samples everything", m.input.Value(), "a rewrite starts from the finding as written")
	require.Contains(t, view(m), "┌─ ✎ Rewrite a.go:3 (its first line) ─", "the text goes in a box titled with what it is for")
	require.Contains(t, view(m), "│ issue (blocking): a.go:3 — samples everything")
	require.Contains(t, view(m), "⏎ save  ·  esc cancel")
	m.input.SetValue("")
	typeText(m, "suggestion: a.go:3 — sample less")
	require.Contains(t, view(m), "→ suggestion: a.go:3 — sample less   edited by you ", "the rewrite goes under the finding it replaces")
	m.key("?")
	require.Contains(t, view(m), "⏎ add  ·  esc cancel")
	typeText(m, "still blocking?")
	m.key("down")
	m.key("x")
	require.Contains(t, view(m), "✗ nitpick: a.go:9 — wrap it   deleted by you ", "a deleted finding is struck out, not gone")
	require.Contains(t, view(m), "a.go  1 issue · 1 nitpick  · 3 changes", "the file's row counts its changes")
	require.Contains(t, view(m), "x keep")
	m.key("A")
	require.Contains(t, view(m), "┌─ A Ask about the whole review ─")
	require.Contains(t, view(m), "Type your question, then press ⏎", "an empty box says what to type")
	typeText(m, "the retry path?")
	require.Contains(t, view(m), "A About the whole review: the retry path?")
	require.Contains(t, view(m), "s send 4 changes  ·  u undo  ·  x keep", "sending leads the keys")
	m.key("u")
	require.Contains(t, view(m), "s send 3 changes")

	require.NotNil(t, m.key("s"))
	require.Equal(t, forms.KeySend, m.pressed)
	require.Equal(t, []forms.Change{
		{Kind: forms.ChangeEdit, Note: "f0", Text: "suggestion: a.go:3 — sample less"},
		{Kind: forms.ChangeAsk, Note: "f0", Text: "still blocking?"},
		{Kind: forms.ChangeDelete, Note: "f1"},
	}, m.changes)
}

func TestAccordion_UnsentChangesAreNeverLostByAccident(t *testing.T) {
	m := editAccordion()
	require.Nil(t, m.key("s"), "nothing to send yet")
	require.Contains(t, view(m), "Nothing to send yet")
	m.key("x")
	require.NotNil(t, m.key("1"), "a deletion needs no reviewer: posting goes ahead at once")
	require.Equal(t, "1", m.pressed)
	require.Equal(t, []forms.Change{{Kind: forms.ChangeDelete, Note: "f0"}}, m.changes, "and the deletion goes with it")

	m = editAccordion()
	m.key("?")
	typeText(m, "still blocking?")
	m.key("x")
	require.Nil(t, m.key("1"), "a question waits")
	require.Contains(t, view(m), "1 question not sent yet. Press s to send, or 1 again to go on without.")
	require.NotNil(t, m.key("1"), "pressed again, it goes ahead")
	require.Equal(t, []forms.Change{{Kind: forms.ChangeDelete, Note: "f0"}}, m.changes, "without the question, with the deletion")

	m = editAccordion()
	m.key("x")
	m.key("?")
	typeText(m, "why?")
	m.key("p")
	require.Contains(t, view(m), "1 change of yours go up with the review when you post it; any other pick drops them.", "the list says what goes up")
	require.Contains(t, view(m), "1 question not sent: picking below drops them.  s send them first")
	require.NotNil(t, m.key("s"), "s sends from the list")
	require.Equal(t, forms.KeySend, m.pressed)

	m = editAccordion()
	m.key("x")
	require.Nil(t, m.key("c"), "a key that posts nothing would drop the deletion, so it waits")
	require.Contains(t, view(m), "1 change not posted or sent. Press s to send, or c again to go on without them.")
	require.NotNil(t, m.key("c"))
	require.Empty(t, m.changes, "and nothing goes with it")

	m = editAccordion()
	m.a.Keys = []forms.Action{{Key: "c", Label: "chat about it"}}
	m.key("x")
	m.key("p")
	require.Contains(t, view(m), "1 change of yours: picking below drops them.  s send them first", "with nothing that posts, the list warns")

	m = editAccordion()
	m.key("x")
	require.Nil(t, m.key("q"), "leaving loses the deletion, so it waits")
	m.key("down") // any other key puts the notice away
	require.Nil(t, m.key("q"), "q must be pressed twice in a row")
	require.NotNil(t, m.key("q"))
}

func TestAccordion_EscCancelsTypingAndAnEmptyRewriteKeepsTheFinding(t *testing.T) {
	m := editAccordion()
	m.key("?")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("why")})
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	require.False(t, m.typing)
	require.Empty(t, m.changes)
	m.key("e")
	m.input.SetValue("")
	typeText(m, "")
	require.Empty(t, m.changes, "an empty rewrite is no rewrite")
	m.key("e")
	typeText(m, "")
	require.Empty(t, m.changes, "a rewrite that changes nothing is no rewrite")
}

func TestAccordion_TheListGroupsTheWaysToFinish(t *testing.T) {
	m := editAccordion()
	m.a.Keys = []forms.Action{
		{Key: "1", Label: "post as Approve", Group: "Post as"},
		{Key: "4", Label: "post as separate comments", Group: "Or"},
		{Key: "c", Label: "chat about it", Group: "Or"},
	}
	m.key("p")
	require.Contains(t, view(m), "Post as\n  1 Approve\nOr\n  4 Separate comments\n  c Chat about it\n  esc back")
}

func TestAccordion_AClosedSectionStillCountsItsChanges(t *testing.T) {
	m := editAccordion()
	m.key("?")
	typeText(m, "why?")
	m.key("up")
	m.key("left")
	require.Contains(t, view(m), "▸ a.go  1 issue · 1 nitpick  · 1 change")
	m.key("?")
	typeText(m, "the whole file?")
	require.Contains(t, view(m), "? About a.go: the whole file?", "a question about a file names it")
}

func TestAccordion_WithNoSectionOpenTheFirstWithNotesOpens(t *testing.T) {
	m := newAccordion(forms.Accordion{Edits: true, Items: []forms.Section{
		{Title: "Earlier threads", Body: "none"},
		{Title: "a.go", Notes: []forms.Note{{ID: "f0", Body: "- nitpick: a.go:1 x"}}},
	}})
	require.True(t, m.open[1])
	require.Equal(t, 1, m.cursor)
	require.Equal(t, 0, m.sub)
}

func TestAccordion_DeletingARewriteKeepsTheRewrite(t *testing.T) {
	m := editAccordion()
	m.key("e")
	m.input.SetValue("")
	typeText(m, "suggestion: a.go:3 — sample less")
	m.key("x")
	require.Contains(t, view(m), "✗ issue (blocking): a.go:3")
	m.key("x")
	require.Contains(t, view(m), "→ suggestion: a.go:3 — sample less", "x again brings the rewrite back, not the original")
}

func TestAccordion_EnterOnAFindingClosesItsFileOnTheFilesRow(t *testing.T) {
	m := editAccordion()
	m.key("down")
	m.key("enter")
	require.False(t, m.open[0])
	require.Equal(t, 0, m.cursor)
	require.Equal(t, -1, m.sub, "the cursor is on the row it closed, as drawn")
	m.key("down")
	require.Equal(t, 1, m.cursor, "a closed file's findings are skipped")
}

func TestAccordion_TheFooterHeightMatchesTheFooter(t *testing.T) {
	steps := []struct {
		name string
		act  func(m *accordion)
	}{
		{name: "on a finding", act: func(*accordion) {}},
		{name: "with a notice", act: func(m *accordion) { m.key("s") }},
		{name: "typing", act: func(m *accordion) { m.key("?") }},
		{name: "a change marked", act: func(m *accordion) { m.Update(tea.KeyMsg{Type: tea.KeyEsc}); m.key("x") }},
		{name: "picking with unsent changes", act: func(m *accordion) { m.key("p") }},
		{name: "back from picking", act: func(m *accordion) { m.key("esc") }},
		{name: "an unsent notice", act: func(m *accordion) { m.key("q") }},
		{name: "after undo", act: func(m *accordion) { m.key("u") }},
	}
	m := editAccordion()
	for _, st := range steps {
		st.act(m)
		require.Len(t, m.footer(m.layout()), m.footerHeight(), st.name)
	}
}

func TestAccordion_NoActionKeysWithoutKeys(t *testing.T) {
	m := newAccordion(forms.Accordion{Items: []forms.Section{{Title: "a"}}})
	require.NotContains(t, view(m), "post")
	require.Nil(t, m.key("p"))
}

func TestAccordion_ANoteOfSeveralLinesIsRewrittenWhole(t *testing.T) {
	m := newAccordion(forms.Accordion{Edits: true, Items: []forms.Section{{Title: "Final comment", Open: true, Notes: []forms.Note{
		{ID: "final", Body: "Close.\n- Fix it.", Raw: "Close.\n- Fix it.", Label: "the final comment"},
	}}}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.key("e")
	require.True(t, m.multiline)
	require.Contains(t, view(m), "✎ Rewrite the final comment")
	require.Contains(t, view(m), "ctrl+s save  ·  ⏎ new line  ·  esc cancel")
	m.area.SetValue("Fine.")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("- Ship it.")})
	require.True(t, m.typing, "enter starts a new line")
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	require.False(t, m.typing)
	require.Equal(t, []forms.Change{{Kind: forms.ChangeEdit, Note: "final", Text: "Fine.\n- Ship it."}}, m.changes)
	require.Contains(t, view(m), "→ Fine.")
	require.Contains(t, view(m), "  - Ship it.   edited by you ")
}

// clickAt presses the left button on screen cell (x, y).
func clickAt(m *accordion, x, y int) {
	m.Update(tea.MouseMsg{X: x, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
}

func TestAccordion_AClickInTheBoxMovesTheCursor(t *testing.T) {
	m := editAccordion()
	m.key("?")
	typeKeysInput(m, "the retry path drops the body")
	top := m.visible() + 1 // the box's top border
	clickAt(m, boxSides+4, top+1)
	require.Equal(t, 4, m.input.Position(), "the cursor goes under the click")
	clickAt(m, boxSides+2, top+5)
	require.Equal(t, 4, m.input.Position(), "a click off the text changes nothing")
	require.True(t, m.typing)

	m = newAccordion(forms.Accordion{Edits: true, Items: []forms.Section{{Title: "Final comment", Open: true, Notes: []forms.Note{
		{ID: "final", Body: "x", Raw: "first line\nsecond line\nthird line", Label: "the final comment"},
	}}}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.key("e")
	top = m.visible() + 1
	clickAt(m, boxSides+3, top+2)
	require.Equal(t, 1, m.area.Line(), "the second row")
	require.Equal(t, 3, m.area.LineInfo().ColumnOffset)
	clickAt(m, boxSides+0, top+1)
	require.Equal(t, 0, m.area.Line())
	require.Equal(t, 0, m.area.LineInfo().ColumnOffset)
}

func typeKeysInput(m *accordion, s string) {
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
}

func TestInputOffset(t *testing.T) {
	require.Equal(t, 0, inputOffset("short", "short ", 5))
	require.Equal(t, 6, inputOffset("aaaaa bbbbb ccc", "bbbbb ccc ", 15), "a long value scrolled to its end")
	require.Equal(t, 0, inputOffset("", "Type your question", 0))
}

func TestAccordion_AFooterKeyIsListed(t *testing.T) {
	m := editAccordion()
	m.a.Keys = append(m.a.Keys, forms.Action{Key: "w", Label: "walkthrough", Footer: true, Keeps: true})
	require.Contains(t, view(m), "w walkthrough")
}

func TestAccordion_YCopiesTheTextUnderTheCursor(t *testing.T) {
	var sys string
	var term strings.Builder
	oldW, oldT := writeClipboard, clipboardTerm
	writeClipboard = func(s string) error { sys = s; return nil }
	clipboardTerm = &term
	t.Cleanup(func() { writeClipboard, clipboardTerm = oldW, oldT })

	m := editAccordion()
	m.key("y")
	require.Equal(t, "- issue (blocking): a.go:3 samples everything", sys, "the note picked, without colours")
	require.Contains(t, term.String(), "\x1b]52;c;", "and through the terminal, which reaches the clipboard over ssh")
	require.Contains(t, view(m), "Copied a.go:3.")
	m.key("up")
	m.key("y")
	require.True(t, strings.HasPrefix(sys, "a.go\n\n- issue (blocking)"), "on a file's row, the whole file: %q", sys)
}

func TestAccordion_MHandsTheMouseToTheTerminalForSelecting(t *testing.T) {
	m := editAccordion()
	require.NotNil(t, m.key("m"))
	require.True(t, m.selecting)
	require.Contains(t, view(m), "Drag to select text")
	require.Contains(t, view(m), "m mouse back")
	require.NotNil(t, m.key("m"))
	require.False(t, m.selecting)
}
