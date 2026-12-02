package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/codeliter/codeforge/src/forms"
)

// Getting around a long review: searching its text, jumping from finding to finding, opening the code a finding is
// about, showing more of it, marking what has been read, and the list of keys.

const (
	// changeSearch is what the input is for while the user types a search: it marks no change.
	changeSearch forms.ChangeKind = "search"
	// The escapes that mark a search match and that open and close a link (OSC 8).
	matchOn, matchOff = "\x1b[7m", "\x1b[27m"
	linkOpen, linkEnd = "\x1b]8;;", "\x1b\\"
	linkShut          = linkOpen + linkEnd
	// An escape sequence starts with esc and one more byte that says its kind; one that sets a text (OSC) may end with bel.
	esc, bel = 0x1b, 0x07
	escStart = 2
	// paneGap is the room between the outline and the text; minBeside the least width the text keeps beside the outline.
	paneGap   = 3
	minBeside = 60
	// hitLead is how far down the screen a match is put, as a divisor of its height: a third, so what leads to it shows.
	hitLead = 3
	// outlineWords is how much of a note the outline shows after its place.
	outlineWords = 12
)

// escapeEnd is the index just past the escape sequence that starts at s[i].
func escapeEnd(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[':
		for j := i + escStart; j < len(s); j++ {
			if s[j] >= 0x40 && s[j] <= 0x7e {
				return j + 1
			}
		}
		return len(s)
	case ']':
		for j := i + escStart; j < len(s); j++ {
			if s[j] == bel {
				return j + 1
			}
			if s[j] == esc && j+1 < len(s) && s[j+1] == '\\' {
				return j + escStart
			}
		}
		return len(s)
	}
	return i + escStart
}

// inject puts open before the from-th character s shows and shut after the one before the to-th, counting no escape
// sequence. open is written again after every sequence inside, so a colour reset in the text does not end it early.
func inject(s string, from, to int, open, shut string) string {
	if from >= to {
		return s
	}
	var b strings.Builder
	col, in := 0, false
	for i := 0; i < len(s); {
		if s[i] == esc {
			j := escapeEnd(s, i)
			b.WriteString(s[i:j])
			if in {
				b.WriteString(open)
			}
			i = j
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		if col == from {
			b.WriteString(open)
			in = true
		}
		b.WriteString(s[i : i+size])
		col++
		i += size
		if col == to && in {
			b.WriteString(shut)
			in = false
		}
	}
	if in {
		b.WriteString(shut)
	}
	return b.String()
}

// folded is s in lower case, character by character, so the n-th character of the result is the n-th of s: lowering
// a whole string can change how many characters it has.
func folded(s string) []rune {
	out := []rune(s)
	for i, r := range out {
		out[i] = unicode.ToLower(r)
	}
	return out
}

// matches lists where text shows query, by character, one match after the other; both are folded.
func matches(text, query []rune) []int {
	var at []int
	for i := 0; len(query) > 0 && i+len(query) <= len(text); i++ {
		if slices.Equal(text[i:i+len(query)], query) {
			at = append(at, i)
			i += len(query) - 1
		}
	}
	return at
}

// marked is line with every place it shows query, whatever its case, in reverse video.
func marked(line, query string) string {
	if query == "" {
		return line
	}
	q := folded(query)
	for _, from := range matches(folded(ansi.Strip(line)), q) {
		line = inject(line, from, from+len(q), matchOn, matchOff)
	}
	return line
}

// safeLink is link when a terminal can be handed it: a URL with no control character in it, which would end the
// escape sequence it is written in and start another.
func safeLink(link string) string {
	if link == "" || strings.ContainsFunc(link, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	return link
}

// linked is line with the first place it shows label leading to link.
func linked(line, label, link string) (string, bool) {
	i := strings.Index(ansi.Strip(line), label)
	if i < 0 {
		return line, false
	}
	from := utf8.RuneCountInString(ansi.Strip(line)[:i])
	return inject(line, from, from+utf8.RuneCountInString(label), linkOpen+link+linkEnd, linkShut), true
}

// paneWidth is the width of the outline beside the text, 0 when it is not shown: put away, not offered, or on a
// terminal too narrow to hold both.
func (m *accordion) paneWidth() int {
	if !m.pane || m.a.Outline <= 0 || m.width < m.a.Outline+paneGap+minBeside {
		return 0
	}
	return m.a.Outline
}

// textWidth is the room the sections have: the terminal's width, less the outline beside them.
func (m *accordion) textWidth() int {
	if p := m.paneWidth(); p > 0 {
		return m.width - p - paneGap
	}
	return m.width
}

// isAction reports whether k is one of the caller's keys, which the view's own keys never take.
func (m *accordion) isAction(k string) bool {
	return slices.ContainsFunc(m.a.Keys, func(a forms.Action) bool { return a.Key == k })
}

// navKey handles the keys for getting around; done reports whether k was one of them.
func (m *accordion) navKey(k string) (done bool, cmd tea.Cmd) {
	switch k {
	case "/":
		m.typing, m.multiline, m.pending = true, false, forms.Change{Kind: changeSearch}
		m.input.SetValue(m.query)
		m.input.CursorEnd()
		m.input.Width = max(1, m.width-boxPadding)
		m.input.Placeholder = "Type what to find, then press ⏎"
		m.input.Focus()
	case "n":
		m.step(1)
	case "N":
		m.step(-1)
	case "esc":
		if m.query == "" {
			return false, nil
		}
		m.query, m.hit = "", -1
	case "]", "[":
		dir := 1
		if k == "[" {
			dir = -1
		}
		if !m.a.Edits {
			m.jumpSection(dir)
		} else if !m.jumpNote(dir, false, func(forms.Note) bool { return true }) {
			m.notice = "No finding that way."
		}
	case "}":
		m.jumpSection(1)
	case "{":
		m.jumpSection(-1)
	case forms.KeyBlocking:
		if !m.jumpNote(1, true, func(n forms.Note) bool { return n.Blocking && !m.deleted(n.ID) }) {
			m.notice = "No blocking finding here."
		}
	case "H":
		m.help, m.helpTop = true, 0
	case forms.KeyOpen:
		return true, m.openPlace()
	case "r":
		m.toggleViewed()
	case "t":
		if m.a.Outline <= 0 {
			return false, nil
		}
		m.pane = !m.pane
		if m.pane && m.paneWidth() == 0 {
			m.notice = "The terminal is too narrow for the outline beside the review."
		}
		m.follow()
	case forms.KeyExplain:
		note, onNote := m.note()
		if !m.a.Edits || m.a.Explain == "" {
			return false, nil
		}
		if !onNote || m.deleted(note.ID) {
			m.notice = "Move to a finding first (↓) to have it explained."
			break
		}
		if m.find(forms.ChangeAsk, note.ID, "") < 0 {
			m.changes = append(m.changes, forms.Change{Kind: forms.ChangeAsk, Note: note.ID, Text: m.a.Explain})
		}
		m.pressed = forms.KeySend
		return true, tea.Quit
	default:
		return m.moreKey(k), nil
	}
	return true, nil
}

// moreKey shows or puts away what the note under the cursor offers on k; it reports whether the note offers it.
func (m *accordion) moreKey(k string) bool {
	note, ok := m.note()
	if !ok {
		return false
	}
	i := slices.IndexFunc(note.More, func(x forms.More) bool { return x.Key == k })
	if i < 0 {
		return false
	}
	switch {
	case !note.More[i].Swap:
		if m.under[note.ID] == nil {
			m.under[note.ID] = map[string]bool{}
		}
		m.under[note.ID][k] = !m.under[note.ID][k]
	case m.swap[note.ID] == k:
		delete(m.swap, note.ID)
	default:
		m.swap[note.ID] = k
	}
	m.follow()
	return true
}

// search takes what the user typed: every section that has it opens, and the view goes to the first match at or
// below what is on screen. An empty search clears the last one.
func (m *accordion) search(text string) {
	m.query, m.hit = string(folded(strings.TrimSpace(text))), -1
	if m.query == "" {
		return
	}
	for i, s := range m.a.Items {
		parts := []string{s.Title, s.Summary, s.Body}
		for _, n := range s.Notes {
			parts = append(parts, m.noteLines(n)...)
		}
		if len(matches(folded(ansi.Strip(strings.Join(parts, "\n"))), []rune(m.query))) > 0 {
			m.open[i] = true
		}
	}
	m.hit = m.offset - 1
	m.step(1)
}

// hits lists the lines of the view that show the search.
func (m *accordion) hits(lay layout) []int {
	var out []int
	if m.query == "" {
		return nil
	}
	for i, l := range lay.lines {
		if len(matches(folded(ansi.Strip(l)), []rune(m.query))) > 0 {
			out = append(out, i)
		}
	}
	return out
}

// step goes to the next match (dir 1) or the one before (dir -1), around the end.
func (m *accordion) step(dir int) {
	if m.query == "" {
		m.notice = "No search yet: press / and type what to find."
		return
	}
	lay := m.layout()
	hits := m.hits(lay)
	if len(hits) == 0 {
		m.notice = fmt.Sprintf("Nothing here says %q.", m.query)
		m.hit = -1
		return
	}
	next := hits[0]
	if dir > 0 {
		if i := slices.IndexFunc(hits, func(h int) bool { return h > m.hit }); i >= 0 {
			next = hits[i]
		}
	} else {
		next = hits[len(hits)-1]
		for i := len(hits) - 1; i >= 0; i-- {
			if hits[i] < m.hit {
				next = hits[i]
				break
			}
		}
	}
	m.goLine(lay, next)
}

// goLine puts the cursor on the row or note that holds line and scrolls so the line shows.
func (m *accordion) goLine(lay layout, line int) {
	m.hit = line
	for i, row := range lay.rows {
		if row > line {
			break
		}
		m.cursor, m.sub = i, -1
		for j, n := range lay.notes[i] {
			if m.a.Edits && line >= n.start && line < n.end {
				m.sub = j
			}
		}
	}
	visible := m.visible()
	if line < m.offset || line >= m.offset+visible {
		m.offset = line - visible/hitLead
	}
	m.offset = max(0, min(m.offset, len(lay.lines)-visible))
}

// searchStatus says which match the view is on, of how many.
func (m *accordion) searchStatus(lay layout) string {
	if m.query == "" {
		return ""
	}
	hits := m.hits(lay)
	at := slices.Index(hits, m.hit) + 1
	return m.keyHelp("n/N", fmt.Sprintf("%d/%d %q", at, len(hits), m.query))
}

// jumpNote moves the cursor to the next note (dir 1) or the one before (dir -1) that want takes, opening its
// section; around the end too with wrap. It reports whether there was one.
func (m *accordion) jumpNote(dir int, wrap bool, want func(forms.Note) bool) bool {
	type place struct{ i, j int }
	var all []place
	for i, s := range m.a.Items {
		for j, n := range s.Notes {
			if want(n) {
				all = append(all, place{i, j})
			}
		}
	}
	if len(all) == 0 {
		return false
	}
	before := func(p place) bool { return p.i < m.cursor || p.i == m.cursor && p.j < m.sub }
	after := func(p place) bool { return p.i > m.cursor || p.i == m.cursor && p.j > m.sub }
	at := -1
	if dir > 0 {
		at = slices.IndexFunc(all, after)
		if at < 0 && wrap {
			at = 0
		}
	} else {
		for k := len(all) - 1; k >= 0 && at < 0; k-- {
			if before(all[k]) {
				at = k
			}
		}
		if at < 0 && wrap {
			at = len(all) - 1
		}
	}
	if at < 0 {
		return false
	}
	m.cursor, m.sub = all[at].i, all[at].j
	m.open[m.cursor] = true
	m.follow()
	return true
}

// jumpSection moves the cursor to the next section's row, or the one before.
func (m *accordion) jumpSection(dir int) {
	if len(m.a.Items) == 0 {
		return
	}
	next := m.cursor + dir
	if dir < 0 && m.sub >= 0 {
		next = m.cursor // from a note, the row of its own section comes first
	}
	m.cursor, m.sub = max(0, min(next, len(m.a.Items)-1)), -1
	m.follow()
}

// toggleViewed marks the note under the cursor as read, or as not read when it was; on a section's row, all its notes.
func (m *accordion) toggleViewed() {
	if note, ok := m.note(); ok {
		m.viewed[note.ID] = !m.viewed[note.ID]
		return
	}
	if len(m.a.Items) == 0 || len(m.a.Items[m.cursor].Notes) == 0 {
		m.notice = "Nothing to mark as read on this row."
		return
	}
	notes := m.a.Items[m.cursor].Notes
	all := !slices.ContainsFunc(notes, func(n forms.Note) bool { return !m.viewed[n.ID] })
	for _, n := range notes {
		m.viewed[n.ID] = !all
	}
}

// viewedOf counts the notes of section i marked as read.
func (m *accordion) viewedOf(i int) int {
	n := 0
	for _, note := range m.a.Items[i].Notes {
		if m.viewed[note.ID] {
			n++
		}
	}
	return n
}

// viewedIDs lists the notes marked as read, in the order the view shows them.
func (m *accordion) viewedIDs() []string {
	var out []string
	for _, s := range m.a.Items {
		for _, n := range s.Notes {
			if m.viewed[n.ID] {
				out = append(out, n.ID)
			}
		}
	}
	return out
}

// readStatus says how many notes are marked as read, once one is.
func (m *accordion) readStatus() string {
	read, all := 0, 0
	for i, s := range m.a.Items {
		read, all = read+m.viewedOf(i), all+len(s.Notes)
	}
	if read == 0 {
		return ""
	}
	return m.a.Dim + fmt.Sprintf("%d/%d read", read, all) + reset
}

// openedMsg is what comes back when the editor closes.
type openedMsg struct{ err error }

// openPlace opens the code the note under the cursor is about in the user's editor, at its line; a note with only a
// link, or a section's row with one, opens that.
func (m *accordion) openPlace() tea.Cmd {
	note, onNote := m.note()
	link := ""
	if !onNote && len(m.a.Items) > 0 {
		link = safeLink(m.a.Items[m.cursor].Link)
	}
	if onNote {
		link = safeLink(note.Link)
	}
	editor := strings.Fields(cmpOr(os.Getenv("VISUAL"), os.Getenv("EDITOR")))
	if file := m.fileOf(note); onNote && file != "" && len(editor) > 0 {
		args := editorArgs(editor, file, note.Line)
		cmd := exec.CommandContext(context.Background(), args[0], args[1:]...) //nolint:gosec // the user's own $EDITOR, on a path inside the repository
		return tea.ExecProcess(cmd, func(err error) tea.Msg { return openedMsg{err} })
	}
	switch {
	case strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://"):
		if err := openLink(link); err != nil {
			m.notice = "Could not open " + link + ": " + err.Error()
			break
		}
		m.notice = "Opened " + link
	case onNote && note.Path != "" && len(editor) == 0:
		m.notice = "Set $EDITOR to open " + note.Path + " from here."
	case onNote && note.Path != "":
		m.notice = note.Path + " is not a file in this checkout."
	default:
		m.notice = "Nothing to open on this row: move to a finding (↓)."
	}
	return nil
}

// fileOf is the file a note is about, in full, when it is inside Root: a path that leaves it, by its own words or
// through a link in the checkout, is not opened.
func (m *accordion) fileOf(note forms.Note) string {
	if note.Path == "" || m.a.Root == "" || !filepath.IsLocal(note.Path) {
		return ""
	}
	root, err := filepath.EvalSymlinks(m.a.Root)
	if err != nil {
		return ""
	}
	file, err := filepath.EvalSymlinks(filepath.Join(root, note.Path))
	if err != nil {
		return ""
	}
	if rel, err := filepath.Rel(root, file); err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	return file
}

// editorArgs is the command that opens file at line in editor, which is $EDITOR split at its spaces. Editors that
// take "+line file" are the rule; the ones that want the line another way are known by name.
func editorArgs(editor []string, file string, line int) []string {
	args := slices.Clone(editor)
	if line < 1 {
		return append(args, file)
	}
	at := file + ":" + strconv.Itoa(line)
	switch strings.TrimSuffix(filepath.Base(editor[0]), ".exe") {
	case "code", "code-insiders", "codium", "cursor", "windsurf":
		return append(args, "--goto", at)
	case "zed", "subl", "hx", "helix", "mate":
		return append(args, at)
	case "idea", "goland", "pycharm", "webstorm", "phpstorm", "rubymine", "clion", "rustrover":
		return append(args, "--line", strconv.Itoa(line), file)
	}
	return append(args, "+"+strconv.Itoa(line), file)
}

// openLink hands a URL to the system's opener; tests replace it.
var openLink = func(link string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	cmd := exec.CommandContext(context.Background(), opener, link) //nolint:gosec // an http(s) URL, passed as one argument
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%s: %w", opener, err)
	}
	go cmd.Wait() //nolint:errcheck // the opener's own exit says nothing the view can act on
	return nil
}

// outlineRow is one line of the outline: a section's row, or one of its notes.
type outlineRow struct {
	text      string
	sec, note int
}

// outline lists every section and, under it, every note on a line each, whether the section is open or not: what
// the review holds, at a glance, with the cursor's place in it.
func (m *accordion) outline() []outlineRow {
	var rows []outlineRow
	bar := func(on bool) string {
		if on {
			return m.a.Accent + "▌" + reset
		}
		return " "
	}
	for i, s := range m.a.Items {
		title := ansi.Strip(s.Title)
		rows = append(rows, outlineRow{text: bar(i == m.cursor && m.sub < 0) + s.Title, sec: i, note: -1})
		for j, n := range s.Notes {
			sign := m.a.Dim + "·" + reset
			switch {
			case m.deleted(n.ID):
				sign = m.a.Warn + "✗" + reset
			case m.viewed[n.ID]:
				sign = m.a.Dim + "✓" + reset
			case n.Blocking:
				sign = m.a.Warn + "●" + reset
			}
			first, _, _ := strings.Cut(strings.TrimSpace(cmpOr(n.Raw, ansi.Strip(n.Body))), "\n")
			first = strings.TrimPrefix(strings.TrimSpace(first), "- ")
			// Under its file's row a place needs only its line, and that once.
			at := n.Label
			if rest := strings.TrimPrefix(n.Label, title); rest != n.Label && strings.HasPrefix(rest, ":") {
				at = rest
			}
			if n.Label != "" && strings.Contains(first, n.Label) {
				first = at + " " + strings.NewReplacer(n.Label+" — ", "", n.Label, "").Replace(first)
			}
			words := strings.Fields(first)
			text := strings.Join(words[:min(len(words), outlineWords)], " ")
			if m.viewed[n.ID] || m.deleted(n.ID) {
				text = m.a.Dim + text + reset
			}
			rows = append(rows, outlineRow{text: bar(i == m.cursor && j == m.sub) + " " + sign + " " + text, sec: i, note: j})
		}
	}
	return rows
}

// followPane scrolls the outline so the cursor's line in it shows.
func (m *accordion) followPane(rows []outlineRow, visible int) {
	at := slices.IndexFunc(rows, func(r outlineRow) bool { return r.sec == m.cursor && r.note == m.sub })
	if at < 0 {
		at = slices.IndexFunc(rows, func(r outlineRow) bool { return r.sec == m.cursor })
	}
	if at >= m.paneTop+visible {
		m.paneTop = at - visible + 1
	}
	if at >= 0 && at < m.paneTop {
		m.paneTop = at
	}
	m.paneTop = max(0, min(m.paneTop, len(rows)-visible))
}

// beside draws the outline to the left of the lines shown.
func (m *accordion) beside(shown []string) []string {
	pane := m.paneWidth()
	rows := m.outline()
	m.followPane(rows, len(shown))
	out := make([]string, len(shown))
	for k, l := range shown {
		left := ""
		if at := m.paneTop + k; at < len(rows) {
			left = ansi.Truncate(rows[at].text, pane, "…")
		}
		out[k] = left + reset + strings.Repeat(" ", max(0, pane-ansi.StringWidth(left))) + m.a.Dim + " │ " + reset + l
	}
	return out
}

// clickPane puts the cursor on the outline line that was clicked, opening its section.
func (m *accordion) clickPane(y int) {
	rows := m.outline()
	at := m.paneTop + y
	if at < 0 || at >= len(rows) {
		return
	}
	m.cursor, m.sub = rows[at].sec, -1
	if rows[at].note >= 0 {
		m.open[m.cursor] = true
		if m.a.Edits {
			m.sub = rows[at].note
		}
	}
	m.follow()
	if rows[at].note >= 0 && !m.a.Edits {
		// Without a cursor on notes, the note itself is brought to the top.
		if lay := m.layout(); rows[at].note < len(lay.notes[m.cursor]) {
			m.offset = max(0, min(lay.notes[m.cursor][rows[at].note].start, len(lay.lines)-m.visible()))
		}
	}
}

// helpLines is the list of every key, by what it is for; only the keys this view has are listed.
func (m *accordion) helpLines() []string {
	var lines []string
	head := func(s string) { lines = append(lines, "", m.a.Accent+s+reset) }
	const keyColumn = 16
	key := func(k, what string) {
		lines = append(lines, "  "+m.a.Accent+k+reset+strings.Repeat(" ", max(1, keyColumn-ansi.StringWidth(k)))+what)
	}
	notes := slices.ContainsFunc(m.a.Items, func(s forms.Section) bool { return len(s.Notes) > 0 })
	lines = append(lines, m.a.Accent+"Keys"+reset+m.a.Dim+"   ↑ ↓ scroll this list; any other key closes it"+reset)
	head("Move")
	key("↑ ↓  j k", "one row up or down")
	if m.a.Edits && notes {
		key("] [", "the next finding, or the one before")
	}
	key("} {", "the next section, or the one before")
	if slices.ContainsFunc(m.a.Items, func(s forms.Section) bool {
		return slices.ContainsFunc(s.Notes, func(n forms.Note) bool { return n.Blocking })
	}) {
		key(forms.KeyBlocking, "the next blocking finding")
	}
	key("g G", "the first row, or the last")
	key("pgup pgdn  b f", "a page up or down; the wheel scrolls too")
	head("Read")
	key("⏎ space  → ←", "open or close the row")
	key("a", "open every row, or close them all")
	key("/", "search the text; n and N step through the matches, esc clears it")
	if notes {
		key(forms.KeyOpen, "open the code in $EDITOR at the finding's line, or its link")
		var seen []string
		for _, s := range m.a.Items {
			for _, n := range s.Notes {
				for _, more := range n.More {
					if !slices.Contains(seen, more.Key) {
						seen = append(seen, more.Key)
						key(more.Key, more.Label+"; again puts it away")
					}
				}
			}
		}
		key("r", "mark the finding as read, or a file's row for all its findings")
	}
	if m.a.Outline > 0 {
		key("t", "show or hide the outline beside the review")
	}
	key("y", "copy the text under the cursor")
	key("m", "let the terminal select text with the mouse; again takes it back")
	if m.a.Edits {
		head("Change")
		key("e", "rewrite the finding")
		key("x", "delete the finding; again keeps it")
		key("?", "ask the reviewer about the finding or the file under the cursor")
		key("A", "ask about the whole review")
		if m.a.Explain != "" {
			key(forms.KeyExplain, "have the reviewer explain the finding now: why it matters and how sure it is")
		}
		key("u", "undo the last change marked")
		key(forms.KeySend, "send the changes marked: rewrites and deletions apply, questions are answered")
	}
	head("Finish")
	if m.a.Edits && len(m.a.Keys) > 0 {
		key("p", "list the ways to finish")
	}
	for _, act := range m.a.Keys {
		key(act.Key, act.Label)
	}
	key("q  esc", "leave")
	return lines
}
