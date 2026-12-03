package src

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func graphStops(files ...string) []walkStop {
	stops := make([]walkStop, len(files))
	for i, f := range files {
		stops[i] = walkStop{Path: f, Line: i + 1}
	}
	return stops
}

// vertexAt finds the dot of the vertex named label: the row above its name, in its middle.
func vertexAt(t *testing.T, lines []string, label string) (row, col int) {
	t.Helper()
	for r, l := range lines {
		if at := strings.Index(l, label); at >= 0 {
			at = len([]rune(l[:at]))
			mid := at + len([]rune(label))/2
			require.Positive(t, r, label)
			above := []rune(lines[r-1])
			require.Less(t, mid, len(above)+1, label)
			require.Equal(t, '●', above[mid], "the dot of %s sits above the middle of its name", label)
			return r - 1, mid
		}
	}
	t.Fatalf("no vertex %s in\n%s", label, strings.Join(lines, "\n"))
	return 0, 0
}

func TestReviewMapGraph_DrawsVerticesAndTheCallsBetweenThem(t *testing.T) {
	nodes := []mapNode{{Name: "enrichReview", Uses: []int{1, 2}}, {Name: "placeLink"}, {Name: "reviewMapNodes", Uses: []int{3}}, {Name: "genomeMap"}, {Name: "unrelated"}}
	out, targets := reviewMapGraph(graphStops("a.go", "a.go", "b.go", "b.go", "a.go"), nodes, codeStyle{width: 90})
	parts := strings.Split(out, "\n\n")
	require.Len(t, parts, 3, "the legend, the graph and what stands alone")
	require.Equal(t, "● a.go   ● b.go", parts[0], "a colour for each file")

	lines := strings.Split(parts[1], "\n")
	for _, label := range []string{"(1) enrichReview", "(2) placeLink", "(3) reviewMapNodes", "(4) genomeMap"} {
		vertexAt(t, lines, label)
	}
	for _, l := range lines {
		require.LessOrEqual(t, len([]rune(l)), 90)
	}
	require.Regexp(t, "[\u2801-\u28ff]", parts[1], "the edges are drawn")
	require.Equal(t, 3, strings.Count(parts[1], "→")+strings.Count(parts[1], "←")+strings.Count(parts[1], "↑")+strings.Count(parts[1], "↓")+
		strings.Count(parts[1], "↗")+strings.Count(parts[1], "↖")+strings.Count(parts[1], "↘")+strings.Count(parts[1], "↙"), "an arrow on each call")
	require.NotContains(t, parts[1], "unrelated", "code linked to nothing is not a vertex")
	require.Equal(t, "On their own\n(5) unrelated  a.go:5", parts[2])

	again, _ := reviewMapGraph(graphStops("a.go", "a.go", "b.go", "b.go", "a.go"), nodes, codeStyle{width: 90})
	require.Equal(t, out, again, "the same graph is laid out the same way")

	// Each stop can be clicked where it is drawn: a vertex on its dot and its name, and what stands alone on its name.
	body := strings.Split(out, "\n")
	shown := map[int][]string{}
	for _, p := range targets {
		line := []rune(body[p.Line])
		require.LessOrEqual(t, p.To, len(line))
		shown[p.Stop] = append(shown[p.Stop], string(line[p.From:p.To]))
	}
	require.Equal(t, map[int][]string{
		0: {"●", "(1) enrichReview"}, 1: {"●", "(2) placeLink"}, 2: {"●", "(3) reviewMapNodes"}, 3: {"●", "(4) genomeMap"}, 4: {"(5) unrelated"},
	}, shown)
}

func TestReviewMapGraph_OneFileNeedsNoLegend(t *testing.T) {
	out, _ := reviewMapGraph(graphStops("a.go", "a.go"), []mapNode{{Name: "run", Uses: []int{1}}, {Name: "helper"}}, codeStyle{width: 60})
	require.NotContains(t, out, "a.go")
	require.Contains(t, out, "(1) run")
	require.Contains(t, out, "(2) helper")
}

func TestReviewMapGraph_FallsBackToTheTree(t *testing.T) {
	nodes := []mapNode{{Name: "run", Uses: []int{1}}, {Name: "helper"}}
	tree, targets := reviewMapGraph(graphStops("a.go", "a.go"), nodes, codeStyle{width: 30})
	require.Equal(t, walkMapText(graphStops("a.go", "a.go"), nodes, codeStyle{width: 30}), tree, "too narrow for a graph")
	require.Empty(t, targets, "the tree has nothing to click")
	none, _ := reviewMapGraph(graphStops("a.go", "a.go"), []mapNode{{Name: "a"}, {Name: "b"}}, codeStyle{width: 90})
	require.Empty(t, none, "nothing links")
}
