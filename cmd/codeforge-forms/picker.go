package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/x/ansi"

	"github.com/codeliter/codeforge/src/forms"
)

// pickRow is one line of a picker: a group's heading (opt below zero, n options under it) or one of its options.
type pickRow struct {
	group string
	opt   int
	n     int
}

// picker is the view of a forms.Search field whose options are grouped, or that takes several: a search line that
// takes every key typed, then each group as a heading that opens and closes, its options under it in columns, and a
// tick on what is chosen now.
type picker struct {
	f         forms.Field
	input     textinput.Model
	groups    []string
	rows      []pickRow
	cursor    int
	offset    int
	width     int
	height    int
	collapsed map[string]bool
	picked    map[string]bool
	order     []string // what is ticked, in the order it was ticked
	chosen    string
	aborted   bool
}

const (
	bold = "\x1b[1m"
	// pickerChrome is the lines around the list: title, description, a blank, the search line, a blank, the column
	// header, the position, a blank and the keys.
	pickerChrome = 9
	// pickerIndent is what comes before an option's label: the margin, the branch and the tick.
	pickerIndent = 7
	minLabel     = 10
	// previewLines is the most excerpts shown under the list; previewRows adds the blank line under them.
	previewLines = 2
	previewRows  = previewLines + 1
	// paneRule is what parts the list from the pane beside it, and minPane and maxPane how wide the pane's text is.
	paneRule = " │ "
	minPane  = 36
	maxPane  = 80
	// previewList is the fewest rows the list keeps with a preview: on a shorter screen the preview goes.
	previewList = 8
)

// grouped reports whether a Search field is shown as a picker rather than a plain list.
func grouped(f forms.Field) bool {
	return f.Multi || slices.ContainsFunc(f.Options, func(o forms.Option) bool { return o.Group != "" })
}

func newPicker(f forms.Field) *picker {
	m := &picker{f: f, width: startWidth, height: startHeight, collapsed: map[string]bool{}, picked: map[string]bool{}}
	m.input = textinput.New()
	m.input.Prompt = ""
	m.input.Placeholder = cmpOr(f.Placeholder, "Type to search")
	m.input.CharLimit = inputLimit
	m.input.Focus()
	for _, o := range f.Options {
		if !slices.Contains(m.groups, o.Group) {
			m.groups = append(m.groups, o.Group)
		}
	}
	// Only what is offered can be ticked: a saved value that is no longer an option would be answered unseen.
	offered := func(v string) bool {
		return slices.ContainsFunc(f.Options, func(o forms.Option) bool { return o.Value == v })
	}
	for _, v := range f.Values {
		if !offered(v) {
			continue
		}
		if !m.picked[v] {
			m.order = append(m.order, v)
		}
		m.picked[v] = true
	}
	if !f.Multi && offered(f.Value) {
		m.picked[f.Value] = true
	}
	m.filter()
	// What is chosen now starts under the cursor.
	for i, r := range m.rows {
		if r.opt >= 0 && m.picked[f.Options[r.opt].Value] {
			m.cursor = i
			break
		}
	}
	m.follow()
	return m
}

func (*picker) Init() tea.Cmd { return textinput.Blink }

func (m *picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, max(minHeight+pickerChrome, msg.Height)
		m.input.Width = max(1, m.width-boxPadding)
		m.follow()
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			m.aborted = true
			return m, tea.Quit
		case "esc":
			// Esc clears what was typed first, so leaving takes a second press and a search is never lost by accident.
			if m.input.Value() != "" {
				m.input.SetValue("")
				m.filter()
				return m, nil
			}
			m.aborted = true
			return m, tea.Quit
		case "enter":
			return m, m.enter()
		case "ctrl+s":
			if m.f.Multi && len(m.picked) > 0 {
				return m, tea.Quit
			}
			return m, nil
		case "up", "ctrl+p":
			m.move(-1)
			return m, nil
		case "down", "ctrl+n":
			m.move(1)
			return m, nil
		case "tab":
			m.jump(1)
			return m, nil
		case "shift+tab":
			m.jump(-1)
			return m, nil
		case "pgup":
			m.move(-m.visible())
			return m, nil
		case "pgdown":
			m.move(m.visible())
			return m, nil
		}
		before := m.input.Value()
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		if m.input.Value() != before {
			m.filter()
		}
		return m, cmd
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// enter opens or closes the heading under the cursor, or takes the option there: the answer of a picker of one, one
// more or one fewer of a picker of several.
func (m *picker) enter() tea.Cmd {
	if len(m.rows) == 0 {
		return nil
	}
	row := m.rows[m.cursor]
	if row.opt < 0 {
		// While a search is on every match shows, so there is nothing to close.
		if m.input.Value() == "" {
			m.collapsed[row.group] = !m.collapsed[row.group]
			m.filter()
			m.cursor = slices.IndexFunc(m.rows, func(r pickRow) bool { return r.opt < 0 && r.group == row.group })
			m.follow()
		}
		return nil
	}
	value := m.f.Options[row.opt].Value
	if !m.f.Multi {
		m.chosen = value
		return tea.Quit
	}
	if m.picked[value] {
		delete(m.picked, value)
		m.order = slices.DeleteFunc(m.order, func(v string) bool { return v == value })
	} else {
		m.picked[value] = true
		m.order = append(m.order, value)
	}
	return nil
}

// filter lists each group that has an option holding every word typed, in the group's name, the option's label or
// its detail, in any order and any case. A slash separates words, so "sub/son" finds Sonnet under subscriptions.
func (m *picker) filter() {
	words := strings.Fields(strings.ToLower(strings.ReplaceAll(m.input.Value(), "/", " ")))
	m.rows = m.rows[:0]
	for _, g := range m.groups {
		var hits []int
		for i, o := range m.f.Options {
			if o.Group != g {
				continue
			}
			text := strings.ToLower(g + " " + ansi.Strip(o.Label) + " " + o.Detail)
			all := true
			for _, w := range words {
				all = all && strings.Contains(text, w)
			}
			if all {
				hits = append(hits, i)
			}
		}
		if len(hits) == 0 {
			continue
		}
		m.rows = append(m.rows, pickRow{group: g, opt: -1, n: len(hits)})
		if len(words) > 0 || !m.collapsed[g] {
			for _, i := range hits {
				m.rows = append(m.rows, pickRow{group: g, opt: i})
			}
		}
	}
	m.offset = 0
	m.cursor = max(0, slices.IndexFunc(m.rows, func(r pickRow) bool { return r.opt >= 0 }))
}

func (m *picker) move(n int) {
	if len(m.rows) == 0 {
		return
	}
	m.cursor = max(0, min(len(m.rows)-1, m.cursor+n))
	m.follow()
}

// jump moves to the next or the previous group's heading, round the ends.
func (m *picker) jump(dir int) {
	var heads []int
	for i, r := range m.rows {
		if r.opt < 0 {
			heads = append(heads, i)
		}
	}
	if len(heads) == 0 {
		return
	}
	at := 0
	for i, h := range heads {
		if h <= m.cursor {
			at = i
		}
	}
	if dir < 0 && heads[at] < m.cursor {
		at++ // from inside a group, back goes to its own heading first
	}
	m.cursor = heads[(at+dir+len(heads))%len(heads)]
	m.follow()
}

// hasPreviews reports whether any option has a preview. What makes room for one depends on the options and the screen,
// not on the cursor, so the list keeps its size while moving.
func (m *picker) hasPreviews() bool {
	return slices.ContainsFunc(m.f.Options, func(o forms.Option) bool { return len(o.Preview) > 0 })
}

// listWidth is the width of the list beside a pane: its rows without their details, which the pane shows.
func (m *picker) listWidth() int { return pickerIndent + m.labelWidth() + 1 }

// split reports whether previews show in a pane beside the list: where the screen fits both.
func (m *picker) split() bool {
	return m.hasPreviews() && m.height >= pickerChrome+previewList &&
		m.width >= m.listWidth()+ansi.StringWidth(paneRule)+minPane
}

// under reports whether previews show under the list, on a screen too narrow for a pane.
func (m *picker) under() bool {
	return m.hasPreviews() && !m.split() && m.height >= pickerChrome+previewRows+previewList
}

// current is the option under the cursor; ok is false on a heading or an empty list.
func (m *picker) current() (o forms.Option, ok bool) {
	if len(m.rows) == 0 || m.rows[m.cursor].opt < 0 {
		return forms.Option{}, false
	}
	return m.f.Options[m.rows[m.cursor].opt], true
}

// preview is the previewRows lines under the list for the option under the cursor, blank when it has none.
func (m *picker) preview() string {
	lines := make([]string, previewRows)
	o, _ := m.current()
	texts := o.Preview[:min(previewLines, len(o.Preview))]
	width := 0
	for _, t := range texts {
		width = max(width, ansi.StringWidth(t.Label))
	}
	for i, t := range texts {
		pad := strings.Repeat(" ", width-ansi.StringWidth(t.Label))
		lines[i] = ansi.Truncate("  "+dim+t.Label+pad+"  "+ansi.Strip(t.Text)+reset, m.width, "…")
	}
	return strings.Join(lines, "\n") + "\n"
}

// pane is the rows lines beside the list for the option under the cursor: each excerpt wrapped under its label, then
// the option's detail. An excerpt too long for its share of the rows ends in an ellipsis.
func (m *picker) pane(rows int) []string {
	lines := make([]string, 0, rows)
	o, ok := m.current()
	if ok {
		width := min(maxPane, m.width-m.listWidth()-ansi.StringWidth(paneRule))
		var details []string
		if o.Detail != "" {
			details = strings.Split(ansi.Wrap(ansi.Strip(o.Detail), width, ""), "\n")
		}
		for i, t := range o.Preview {
			// What is left after the details, shared by the excerpts still to come, less the label and the blank line.
			share := max(1, (rows-len(lines)-len(details))/(len(o.Preview)-i)-2) //nolint:mnd // the label and the blank
			text := strings.Split(ansi.Wrap(ansi.Strip(t.Text), width, ""), "\n")
			if len(text) > share {
				text = text[:share]
				text[share-1] = ansi.Truncate(text[share-1], width-1, "") + "…"
			}
			lines = append(lines, accent+ansi.Truncate(t.Label, width, "…")+reset)
			lines = append(append(lines, text...), "")
		}
		for _, d := range details {
			lines = append(lines, dim+d+reset)
		}
	}
	lines = lines[:min(rows, len(lines))]
	return append(lines, make([]string, rows-len(lines))...)
}

// visible is how many rows fit on screen.
func (m *picker) visible() int {
	n := m.height - pickerChrome
	if m.under() {
		n -= previewRows
	}
	if m.f.Lines > 0 {
		n = min(n, m.f.Lines)
	}
	return max(1, n)
}

// follow scrolls so the cursor's row is on screen.
func (m *picker) follow() {
	rows := m.visible()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+rows {
		m.offset = m.cursor - rows + 1
	}
	m.offset = max(0, min(m.offset, len(m.rows)-rows))
}

// labelWidth is the width of the label column: the widest label, within what the screen leaves for it.
func (m *picker) labelWidth() int {
	w, details := minLabel, false
	for _, o := range m.f.Options {
		w = max(w, ansi.StringWidth(ansi.Strip(o.Label)))
		details = details || o.Detail != ""
	}
	if !details {
		return max(minLabel, min(w, m.width-pickerIndent)) // no second column to leave room for
	}
	return max(minLabel, min(w, m.width-pickerIndent-minLabel))
}

func (m *picker) View() string {
	var b strings.Builder
	cut := func(s string) string { return ansi.Truncate(s, m.width, "…") }
	b.WriteString(cut(accent+m.f.Title+reset) + "\n")
	b.WriteString(cut(dim+m.f.Description+reset) + "\n\n")
	b.WriteString(cut(accent+"⌕ "+reset+m.input.View()) + "\n\n")
	width := m.labelWidth()
	// A tab in the header separates the label column's name from the detail column's.
	header, detail, _ := strings.Cut(m.f.Header, "\t")
	split := m.split()
	if detail != "" && !split {
		header += strings.Repeat(" ", max(0, width-ansi.StringWidth(header))) + "  " + detail
	}
	b.WriteString(cut(dim+strings.Repeat(" ", pickerIndent)+header+reset) + "\n")
	rows := m.visible()
	lines := make([]string, 0, rows)
	if len(m.rows) == 0 {
		lines = append(lines, dim+"  Nothing matches. Esc clears the search."+reset)
	}
	for i := m.offset; i < min(len(m.rows), m.offset+rows); i++ {
		lines = append(lines, m.row(i, width, !split))
	}
	lines = append(lines, make([]string, rows-len(lines))...)
	if split {
		list := m.listWidth()
		for i, side := range m.pane(rows) {
			line := ansi.Truncate(lines[i], list, "…")
			lines[i] = line + strings.Repeat(" ", list-ansi.StringWidth(line)) + dim + paneRule + reset + side
		}
	}
	for _, l := range lines {
		b.WriteString(cut(l) + "\n")
	}
	position := "0 / 0"
	if len(m.rows) > 0 {
		position = fmt.Sprintf("%d / %d", m.cursor+1, len(m.rows))
	}
	b.WriteString(cut(dim+"  "+position+reset) + "\n\n")
	if m.under() {
		b.WriteString(m.preview())
	}
	key := func(k, what string) string { return accent + k + reset + dim + " " + what + reset }
	take := []string{key("⏎", "select")}
	if m.f.Multi {
		take = []string{key("⏎", "tick or untick"), key("ctrl+s", "done")}
	}
	if m.f.Ordered {
		take[0] = key("⏎", "tick in order, or untick")
	}
	keys := slices.Concat([]string{key("type", "search"), key("↑↓", "pick")}, take, []string{key("tab", "next group"), key("esc", "clear, then close")})
	b.WriteString(cut(strings.Join(keys, dim+"  ·  "+reset)))
	return b.String()
}

// row draws the heading or the option at i, with the label column width wide, and the option's detail when asked.
func (m *picker) row(i, width int, withDetail bool) string {
	r := m.rows[i]
	if r.opt < 0 {
		arrow := "▾"
		if m.collapsed[r.group] && m.input.Value() == "" {
			arrow = "▸"
		}
		if i == m.cursor {
			return fmt.Sprintf("%s▌%s %s %s  %d %s", accent, reverse, arrow, r.group, r.n, reset)
		}
		return fmt.Sprintf("  %s %s%s%s%s  %d%s", arrow, bold, r.group, reset, dim, r.n, reset)
	}
	o := m.f.Options[r.opt]
	branch := "├─ "
	if i+1 == len(m.rows) || m.rows[i+1].opt < 0 {
		branch = "└─ "
	}
	tick := "  "
	if m.picked[o.Value] {
		tick = "✓ "
		if m.f.Ordered {
			tick = strconv.Itoa(slices.Index(m.order, o.Value)+1) + " "
		}
	}
	label := ansi.Truncate(ansi.Strip(o.Label), width, "…")
	pad := strings.Repeat(" ", max(0, width-ansi.StringWidth(label)))
	detail := ""
	if withDetail {
		detail = "  " + o.Detail
	}
	if i == m.cursor {
		return accent + "▌" + reverse + " " + branch + tick + label + pad + detail + " " + reset
	}
	colour := ""
	if m.picked[o.Value] {
		colour = accent
	}
	return "  " + dim + branch + reset + colour + tick + label + reset + pad + dim + detail + reset
}

// showPicker runs a grouped Search field on the alternate screen and answers with the Value picked, or the Values.
func showPicker(f forms.Field) (forms.Answers, error) {
	m := newPicker(f)
	if _, err := tea.NewProgram(m, tea.WithAltScreen()).Run(); err != nil {
		return nil, fmt.Errorf("picker: %w", err)
	}
	if m.aborted {
		return nil, huh.ErrUserAborted
	}
	if !f.Multi {
		return forms.Answers{f.Key: {Value: m.chosen}}, nil
	}
	return forms.Answers{f.Key: {Values: m.values()}}, nil
}

// values is what is ticked: in the order ticked for an ordered picker, else in the order offered.
func (m *picker) values() []string {
	if m.f.Ordered {
		return slices.Clone(m.order)
	}
	var values []string
	for _, o := range m.f.Options {
		if m.picked[o.Value] && !slices.Contains(values, o.Value) {
			values = append(values, o.Value)
		}
	}
	return values
}
