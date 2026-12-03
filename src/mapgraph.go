package src

import (
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The review's map drawn as a graph: each piece of code with findings that calls or is called by another is a vertex,
// its number in brackets and its name, and each call an edge from the caller to what it calls, an arrow where the
// edge meets it. Vertices are laid out by force, as a graph viewer does: edges pull the code that calls each other
// together and every vertex pushes the others away, so what belongs together sits together. Edges are drawn in
// braille, a dot of which is an eighth of a character, so they run at any angle. Vertices are coloured by their file,
// with a legend when there is more than one. Code linked to none is listed after the graph.

const (
	// graphWidest is the most columns the graph takes, however wide the terminal: past it the edges only get longer.
	graphWidest = 110
	// graphNarrowest is the least room the graph is drawn in; a narrower view gets the tree.
	graphNarrowest = 48
	// graphLeastRows and graphMostRows bound the graph's height; it grows by graphGrow rows while its vertices do not
	// fit, and gives way to the tree past the most.
	graphLeastRows = 9
	graphMostRows  = 44
	graphGrow      = 4
	// graphName is the longest name shown on a vertex.
	graphName = 22
	// graphRounds is how many rounds the forces settle the layout in.
	graphRounds = 300
	// graphAspect is how many columns a row is worth: a character is about twice as high as it is wide.
	graphAspect = 2
	// Braille: a character is dotsAcross dots wide and dotsDown high, and is brailleBlank with a bit set for each dot.
	dotsAcross   = 2
	dotsDown     = 4
	brailleBlank = 0x2800
)

// brailleDot is the bit of each dot in a braille character.
var brailleDot = [dotsDown][dotsAcross]rune{{0x01, 0x08}, {0x02, 0x10}, {0x04, 0x20}, {0x40, 0x80}}

// graphArrows points an edge at its vertex, by the direction it comes in: east first, then counterclockwise.
var graphArrows = []rune{'→', '↗', '↑', '↖', '←', '↙', '↓', '↘'}

// graphCanvas is a graph being drawn: braille dots, and text written over them.
type graphCanvas struct {
	w, h  int
	dots  [][]rune
	text  [][]rune
	paint [][]string // the escape each written character is painted with
}

func newGraphCanvas(w, h int) *graphCanvas {
	c := &graphCanvas{w: w, h: h}
	for range h {
		c.dots = append(c.dots, make([]rune, w))
		c.text = append(c.text, make([]rune, w))
		c.paint = append(c.paint, make([]string, w))
	}
	return c
}

// dot sets the dot at x, y, counted in dots from the top left.
func (c *graphCanvas) dot(x, y int) {
	col, row := x/dotsAcross, y/dotsDown
	if x < 0 || y < 0 || col >= c.w || row >= c.h {
		return
	}
	c.dots[row][col] |= brailleDot[y%dotsDown][x%dotsAcross]
}

// dotLine is the dots of a straight line from one point to another, in order.
func dotLine(x0, y0, x1, y1 int) [][2]int {
	dx, dy := abs(x1-x0), -abs(y1-y0)
	sx, sy := sign(x1-x0), sign(y1-y0)
	var out [][2]int
	for e := dx + dy; ; {
		out = append(out, [2]int{x0, y0})
		if x0 == x1 && y0 == y1 {
			return out
		}
		if e2 := 2 * e; e2 >= dy { //nolint:mnd // Bresenham's doubled error
			e += dy
			x0 += sx
		} else {
			e += dx
			y0 += sy
		}
	}
}

// free reports whether s's width of columns at row, col is on the canvas and a column clear of any text.
func (c *graphCanvas) free(row, col, width int) bool {
	if row < 0 || row >= c.h || col < 0 || col+width > c.w {
		return false
	}
	for x := max(0, col-1); x < min(c.w, col+width+1); x++ {
		if c.text[row][x] != 0 {
			return false
		}
	}
	return true
}

// write puts s at row, col over the dots, painted with code.
func (c *graphCanvas) write(row, col int, s, code string) {
	for i, ch := range []rune(s) {
		if col+i < c.w {
			c.text[row][col+i], c.paint[row][col+i] = ch, code
		}
	}
}

// render draws the canvas, the dots in lines, without the blank rows around it or the spaces each row ends with;
// top is the first row drawn.
func (c *graphCanvas) render(st codeStyle, lines string) (out string, top int) {
	blank := func(row int) bool {
		return !slices.ContainsFunc(c.text[row], isSet) && !slices.ContainsFunc(c.dots[row], isSet)
	}
	for top < c.h && blank(top) {
		top++
	}
	var b strings.Builder
	for row := top; row < c.h; row++ {
		end := c.w
		for end > 0 && c.text[row][end-1] == 0 && c.dots[row][end-1] == 0 {
			end--
		}
		var run strings.Builder
		code := ""
		flush := func() {
			if run.Len() > 0 {
				b.WriteString(st.paint(code, run.String()))
				run.Reset()
			}
		}
		for col := range end {
			ch, p := ' ', ""
			switch {
			case c.text[row][col] != 0:
				ch, p = c.text[row][col], c.paint[row][col]
			case c.dots[row][col] != 0:
				ch, p = brailleBlank+c.dots[row][col], lines
			}
			if p != code {
				flush()
				code = p
			}
			if p == "" {
				b.WriteRune(ch) // a space is not painted
				continue
			}
			run.WriteRune(ch)
		}
		flush()
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), top
}

func isSet(r rune) bool { return r != 0 }

// mapTarget is where a stop is drawn on the map: on line Line, the columns From up to To.
type mapTarget struct {
	Line, From, To, Stop int
}

// graphLabel is how a stop is named on the graph: its declaration, or its file where it sits in none, cut to fit.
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

// graphLayout settles where n vertices go, by force: every two push each other away, an edge pulls its ends
// together, and a little gravity keeps what is linked to nothing else from drifting off. It starts from a circle, so
// the same graph is always laid out the same way. The layout is then stretched over the room it has, margin columns
// in from each side and rows high; positions are in columns and rows.
func graphLayout(n int, edges [][2]int, width, rows, margin int) [][2]float64 {
	pos := make([][2]float64, n)
	for k := range pos {
		a := 2 * math.Pi * float64(k) / float64(n)
		pos[k] = [2]float64{math.Cos(a), math.Sin(a)}
	}
	const ideal, near = 1.0, 0.01 // the distance two vertices settle at, and what is as good as on top
	for round := range graphRounds {
		heat := 0.5 * (1 - float64(round)/graphRounds) //nolint:mnd // how far a vertex may move at first
		move := make([][2]float64, n)
		for a := range n {
			for b := a + 1; b < n; b++ {
				dx, dy := pos[a][0]-pos[b][0], pos[a][1]-pos[b][1]
				d := math.Hypot(dx, dy)
				if d < near { // on top of each other: apart along a fixed direction
					dx, dy, d = near, near*float64(b-a), near*math.Hypot(1, float64(b-a))
				}
				f := ideal * ideal / d
				move[a][0] += dx / d * f
				move[a][1] += dy / d * f
				move[b][0] -= dx / d * f
				move[b][1] -= dy / d * f
			}
		}
		for _, e := range edges {
			dx, dy := pos[e[0]][0]-pos[e[1]][0], pos[e[0]][1]-pos[e[1]][1]
			d := math.Max(math.Hypot(dx, dy), 0.01) //nolint:mnd // never divide by nothing
			f := d * d / ideal
			move[e[0]][0] -= dx / d * f
			move[e[0]][1] -= dy / d * f
			move[e[1]][0] += dx / d * f
			move[e[1]][1] += dy / d * f
		}
		for k := range pos {
			move[k][0] -= pos[k][0] * 0.1                            //nolint:mnd // gravity
			move[k][1] -= pos[k][1] * 0.1                            //nolint:mnd // gravity
			d := math.Max(math.Hypot(move[k][0], move[k][1]), 0.001) //nolint:mnd // never divide by nothing
			step := math.Min(d, heat)
			pos[k][0] += move[k][0] / d * step
			pos[k][1] += move[k][1] / d * step
		}
	}
	// Stretched over the room: a vertex's dot is on its row and its name on the row under it.
	stretch := func(axis int, from, to float64) {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, p := range pos {
			lo, hi = math.Min(lo, p[axis]), math.Max(hi, p[axis])
		}
		for k := range pos {
			if hi-lo < 0.001 { //nolint:mnd // all in line
				pos[k][axis] = (from + to) / 2 //nolint:mnd // centred
				continue
			}
			pos[k][axis] = from + (pos[k][axis]-lo)/(hi-lo)*(to-from)
		}
	}
	stretch(0, float64(margin), float64(width-1-margin))
	stretch(1, 0, float64(rows-2)) //nolint:mnd // the last row is for the lowest vertex's name
	return pos
}

// drawGraph draws the linked stops ids as a graph width columns wide and rows high, or reports false when a vertex
// finds no room. A vertex is a dot in its file's colour with its number and name under it.
func drawGraph(stops []walkStop, nodes []mapNode, ids []int, colour map[int]string, width, rows int, st codeStyle) (string, []mapTarget, bool) {
	at := map[int]int{}
	for k, i := range ids {
		at[i] = k
	}
	var edges [][2]int
	degree := make([]int, len(ids))
	labels := make([]string, len(ids))
	widest := 0
	for k, i := range ids {
		for _, j := range nodes[i].Uses {
			edges = append(edges, [2]int{k, at[j]})
			degree[k]++
			degree[at[j]]++
		}
		labels[k] = graphBadge(i) + " " + graphLabel(stops, nodes, i)
		widest = max(widest, len([]rune(labels[k])))
	}
	pos := graphLayout(len(ids), edges, width, rows, widest/2+1) //nolint:mnd // half a name
	c := newGraphCanvas(width, rows)
	// The most linked vertex takes its place first; each other the free place nearest where the forces put it.
	order := make([]int, len(ids))
	for k := range order {
		order[k] = k
	}
	slices.SortStableFunc(order, func(a, b int) int { return degree[b] - degree[a] })
	vertex := make([][2]int, len(ids)) // row, column of the dot
	for _, k := range order {
		i := ids[k]
		wide := len([]rune(labels[k]))
		row, col, ok := c.nearestVertex(int(math.Round(pos[k][1])), int(math.Round(pos[k][0])), wide)
		if !ok {
			return "", nil, false
		}
		c.write(row, col, "●", colour[i])
		badge := graphBadge(i)
		c.write(row+1, col-wide/2, badge, colour[i])                               //nolint:mnd // centred
		c.write(row+1, col-wide/2+len(badge), labels[k][len(badge):], st.pal.bold) //nolint:mnd // centred
		vertex[k] = [2]int{row, col}
	}
	centre := func(k int) (int, int) {
		return vertex[k][1]*dotsAcross + 1, vertex[k][0]*dotsDown + dotsDown/2 //nolint:mnd // centred
	}
	var arrows [][3]int // row, column, direction
	for _, e := range edges {
		x0, y0 := centre(e[0])
		x1, y1 := centre(e[1])
		line := dotLine(x0, y0, x1, y1)
		for _, p := range line {
			c.dot(p[0], p[1])
		}
		// The arrow goes where the edge reaches the vertex it points at.
		for n := len(line) - 1; n >= 0; n-- {
			row, col := line[n][1]/dotsDown, line[n][0]/dotsAcross
			if row >= 0 && row < c.h && col >= 0 && col < c.w && c.text[row][col] == 0 {
				a := math.Atan2(float64(y0-y1), float64(x1-x0))                               // a dot is as wide as it is high
				dir := (int(math.Round(a/(math.Pi/4))) + len(graphArrows)) % len(graphArrows) //nolint:mnd // eight directions
				arrows = append(arrows, [3]int{row, col, dir})
				break
			}
		}
	}
	for _, a := range arrows {
		c.text[a[0]][a[1]], c.paint[a[0]][a[1]] = graphArrows[a[2]], st.pal.dim
	}
	out, top := c.render(st, st.pal.dim)
	var targets []mapTarget
	for k, i := range ids {
		row, col, wide := vertex[k][0]-top, vertex[k][1], len([]rune(labels[k]))
		targets = append(targets, mapTarget{Line: row, From: col, To: col + 1, Stop: i},
			mapTarget{Line: row + 1, From: col - wide/2, To: col - wide/2 + wide, Stop: i}) //nolint:mnd // centred
	}
	return out, targets, true
}

// nearestVertex is the free place nearest row, col for a vertex whose name is wide columns, looking ever further out:
// room for its dot and, on the row under it, its name.
func (c *graphCanvas) nearestVertex(row, col, wide int) (atRow, atCol int, ok bool) {
	fits := func(r, cl int) bool { return c.free(r, cl, 1) && c.free(r+1, cl-wide/2, wide) } //nolint:mnd // centred
	for d := 0; d < max(c.h, c.w); d++ {
		best, found := [2]int{}, false
		bestDist := math.MaxFloat64
		for dr := -d; dr <= d; dr++ {
			for dc := -d * graphAspect; dc <= d*graphAspect; dc++ {
				if max(abs(dr), (abs(dc)+graphAspect-1)/graphAspect) != d || !fits(row+dr, col+dc) {
					continue
				}
				if dist := math.Hypot(float64(dr*graphAspect), float64(dc)); dist < bestDist {
					best, bestDist, found = [2]int{row + dr, col + dc}, dist, true
				}
			}
		}
		if found {
			return best[0], best[1], true
		}
	}
	return 0, 0, false
}

// reviewMapGraph draws the map as a graph of the code with findings and the calls between them, with where each
// stop is drawn. It is "" when no stop uses another, and the tree, with no targets, when the graph does not fit.
func reviewMapGraph(stops []walkStop, nodes []mapNode, st codeStyle) (string, []mapTarget) {
	width := min(st.width, graphWidest)
	linked := make([]bool, len(nodes))
	links := 0
	for i, n := range nodes {
		for _, j := range n.Uses {
			linked[i], linked[j] = true, true
			links++
		}
	}
	if links == 0 {
		return "", nil
	}
	if width < graphNarrowest {
		return walkMapText(stops, nodes, st), nil
	}
	// A colour for each file, in the order the files come in.
	colours := []string{st.pal.accent, st.pal.praise, st.pal.question, st.pal.inline}
	var ids []int
	var files []string
	fileColour, colour := map[string]string{}, map[int]string{}
	for i := range nodes {
		if !linked[i] {
			continue
		}
		ids = append(ids, i)
		f := filepath.Clean(stops[i].Path)
		if _, ok := fileColour[f]; !ok {
			fileColour[f] = colours[len(files)%len(colours)]
			files = append(files, f)
		}
		colour[i] = fileColour[f]
	}
	graph, targets := "", []mapTarget(nil)
	for rows := max(graphLeastRows, len(ids)*2+graphGrow); rows <= graphMostRows && graph == ""; rows += graphGrow { //nolint:mnd // two rows a vertex
		graph, targets, _ = drawGraph(stops, nodes, ids, colour, width, rows, st)
	}
	if graph == "" {
		return walkMapText(stops, nodes, st), nil
	}
	var out []string
	if len(files) > 1 {
		var legend []string
		for _, f := range files {
			legend = append(legend, st.paint(fileColour[f], "●")+" "+st.paint(st.pal.dim, f))
		}
		out = append(out, strings.Join(legend, "   "))
		for k := range targets {
			targets[k].Line += 2 // under the legend and a blank line
		}
	}
	out = append(out, graph)
	line := strings.Count(strings.Join(out, "\n\n"), "\n") + 3 //nolint:mnd // past the graph's last line, a blank line and the heading
	var alone []string
	for i := range nodes {
		if !linked[i] {
			label := graphBadge(i) + " " + graphLabel(stops, nodes, i)
			targets = append(targets, mapTarget{Line: line + len(alone), From: 0, To: len([]rune(label)), Stop: i})
			alone = append(alone, st.paint(st.pal.accent, graphBadge(i))+" "+st.paint(st.pal.bold, graphLabel(stops, nodes, i))+
				"  "+st.paint(st.pal.dim, walkPlace(stops[i])))
		}
	}
	if len(alone) > 0 {
		out = append(out, st.paint(st.pal.dim, "On their own")+"\n"+strings.Join(alone, "\n"))
	}
	return strings.Join(out, "\n\n"), targets
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
