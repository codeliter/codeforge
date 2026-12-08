package src

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The review's map, drawn as flows read top to bottom. Each flow starts at changed code that no other changed code
// calls, and under it, one step in per level, what it calls: every arrow is labelled with the verb ("calls", or
// "uses" when the links are read by name), so "A ─calls─▶ B" reads as a sentence. Each stop is its number, its name
// and where it is. A stop already drawn is named and pointed back to, not opened again, and a call back to a stop on
// the same path says so, so the map never repeats itself or loops. Code linked to nothing is listed last, and a line
// on top says how to read it.

// graphName is the longest name shown for a stop.
const graphName = 32

// mapTarget is where a stop is drawn on the map, so a click on it opens the stop: a line of the map, and the columns
// from and to on it.
type mapTarget struct {
	Line, From, To, Stop int
}

// graphLabel is how a stop is named on the map: its declaration, or its file where it sits in none, cut to fit.
func graphLabel(stops []walkStop, nodes []mapNode, i int) string {
	name := nodes[i].Name
	if name == "" {
		name = filepath.Base(stops[i].Path)
	}
	if r := []rune(name); len(r) > graphName {
		name = string(r[:graphName-1]) + "…"
	}
	return name
}

// graphBadge is stop i's number as the map shows it.
func graphBadge(i int) string { return "(" + strconv.Itoa(i+1) + ")" }

// mapLine is one line of the map: its painted text, how wide it shows, and the stop it names (-1 for none), with the
// columns its badge and name take and the place written after it.
type mapLine struct {
	text   string
	width  int
	stop   int
	at, to int
	place  string
}

// flowMap draws the map as flows; verb is how a link reads ("calls" or "uses"). It returns the map and where each
// stop is drawn, and "" when no stop links to another.
func flowMap(stops []walkStop, nodes []mapNode, verb string, st codeStyle) (string, []mapTarget) {
	used := make([]bool, len(nodes))
	links := 0
	for _, n := range nodes {
		for _, j := range n.Uses {
			used[j] = true
			links++
		}
	}
	if links == 0 {
		return "", nil
	}
	dim := func(s string) string { return st.paint(st.pal.dim, s) }
	wide := utf8.RuneCountInString
	arrow := "─" + verb + "─▶ "
	var lines []mapLine
	plain := func(text string, shown int) { lines = append(lines, mapLine{text: text, width: shown, stop: -1}) }
	stopLine := func(lead string, leadWide, i int, note string) {
		badge, name := graphBadge(i), graphLabel(stops, nodes, i)
		w := leadWide + wide(badge) + 1 + wide(name)
		lines = append(lines, mapLine{text: lead + st.paint(st.pal.accent, badge) + " " + st.paint(st.pal.bold, name),
			width: w, stop: i, at: leadWide, to: w, place: walkPlace(stops[i]) + note})
	}

	drawn, onPath := make([]bool, len(nodes)), make([]bool, len(nodes))
	flowOf := make([]int, len(nodes))
	var draw func(i, flow int, under string, underWide int)
	draw = func(i, flow int, under string, underWide int) {
		drawn[i], flowOf[i], onPath[i] = true, flow, true
		defer func() { onPath[i] = false }()
		for k, j := range nodes[i].Uses {
			branch, next := "├", "│"
			if k == len(nodes[i].Uses)-1 {
				branch, next = "└", " "
			}
			lead, leadWide := under+dim(branch+arrow), underWide+wide(branch+arrow)
			switch {
			case onPath[j]:
				stopLine(lead, leadWide, j, "  ↺ back up this flow")
			case drawn[j] && flowOf[j] == flow:
				stopLine(lead, leadWide, j, "  ↑ shown above")
			case drawn[j]:
				stopLine(lead, leadWide, j, "  ↑ see flow "+strconv.Itoa(flowOf[j]))
			default:
				stopLine(lead, leadWide, j, "")
				pad := next + strings.Repeat(" ", wide(arrow))
				draw(j, flow, under+dim(pad), underWide+wide(pad))
			}
		}
	}

	legend := "A " + arrow + "B: A " + verb + " B. Each flow starts where nothing else " + verb + " in."
	plain(dim(legend), wide(legend))
	flows := 0
	start := func(i int) {
		flows++
		head := "Flow " + strconv.Itoa(flows)
		plain("", 0)
		plain(st.paint(st.pal.bold, head)+dim(" · starts at ")+st.paint(st.pal.accent, graphBadge(i)), wide(head+" · starts at "+graphBadge(i)))
		stopLine("", 0, i, "")
		draw(i, flows, "", 0)
	}
	// What nothing calls starts a flow; stops that only call each other have no such start, and the first is one.
	for i, n := range nodes {
		if !used[i] && len(n.Uses) > 0 {
			start(i)
		}
	}
	for i, n := range nodes {
		if !drawn[i] && len(n.Uses) > 0 {
			start(i)
		}
	}
	var alone []int
	for i := range nodes {
		if !drawn[i] {
			alone = append(alone, i)
		}
	}
	if len(alone) > 0 {
		note := " · linked to none of the rest"
		plain("", 0)
		plain(st.paint(st.pal.bold, "On their own")+dim(note), wide("On their own"+note))
		for _, i := range alone {
			stopLine("", 0, i, "")
		}
	}

	// The places line up in one column where that fits; else each follows its name.
	column := 0
	for _, l := range lines {
		if l.stop >= 0 {
			column = max(column, l.width)
		}
	}
	column += 3 //nolint:mnd // the gap before the places
	// A note after a place may run past the edge; the place itself decides.
	aligned := true
	for _, l := range lines {
		if l.stop >= 0 && st.width > 0 && column+wide(walkPlace(stops[l.stop])) > st.width {
			aligned = false
		}
	}
	out := make([]string, 0, len(lines))
	var targets []mapTarget
	for n, l := range lines {
		text := l.text
		if l.stop >= 0 {
			gap := 2 //nolint:mnd // two spaces
			if aligned {
				gap = column - l.width
			}
			text += strings.Repeat(" ", gap) + dim(l.place)
			targets = append(targets, mapTarget{Line: n, From: l.at, To: l.to, Stop: l.stop})
		}
		out = append(out, text)
	}
	return strings.Join(out, "\n"), targets
}

// reviewMapGraph draws the review's map as flows, with where each stop is drawn; "" when no stop uses another.
// fromGenome says the links are calls read from the Genome rather than names found in the code.
func reviewMapGraph(stops []walkStop, nodes []mapNode, fromGenome bool, st codeStyle) (string, []mapTarget) {
	verb := "uses"
	if fromGenome {
		verb = "calls"
	}
	return flowMap(stops, nodes, verb, st)
}
