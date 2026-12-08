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

func TestReviewMapGraph_DrawsEachFlowWithLabelledArrows(t *testing.T) {
	nodes := []mapNode{
		{Name: "enrichReview", Uses: []int{1, 2}}, {Name: "placeLink"}, {Name: "reviewMapNodes", Uses: []int{3}},
		{Name: "genomeMap"}, {Name: "unrelated"}, {Name: "render", Uses: []int{3}},
	}
	out, targets := reviewMapGraph(graphStops("a.go", "a.go", "b.go", "b.go", "a.go", "c.go"), nodes, true, codeStyle{width: 100})
	require.Equal(t, `How to read it: A ─calls─▶ B means A calls B. A flow starts at changed code that nothing else here calls.

Flow 1 · starts at (1)
(1) enrichReview                    a.go:1
├─calls─▶ (2) placeLink             a.go:2
└─calls─▶ (3) reviewMapNodes        b.go:3
          └─calls─▶ (4) genomeMap   b.go:4

Flow 2 · starts at (6)
(6) render                          c.go:6
└─calls─▶ (4) genomeMap             b.go:4  ↑ see flow 1

On their own · linked to none of the rest
(5) unrelated                       a.go:5`, out)

	again, _ := reviewMapGraph(graphStops("a.go", "a.go", "b.go", "b.go", "a.go", "c.go"), nodes, true, codeStyle{width: 100})
	require.Equal(t, out, again, "the same map every time")

	// Each stop can be clicked where it is named.
	body := strings.Split(out, "\n")
	shown := map[int][]string{}
	for _, p := range targets {
		shown[p.Stop] = append(shown[p.Stop], string([]rune(body[p.Line])[p.From:p.To]))
	}
	require.Equal(t, map[int][]string{
		0: {"(1) enrichReview"}, 1: {"(2) placeLink"}, 2: {"(3) reviewMapNodes"}, 3: {"(4) genomeMap", "(4) genomeMap"},
		4: {"(5) unrelated"}, 5: {"(6) render"},
	}, shown)
}

func TestReviewMapGraph_ReadByNameSaysUses(t *testing.T) {
	out, _ := reviewMapGraph(graphStops("a.go", "a.go"), []mapNode{{Name: "run", Uses: []int{1}}, {Name: "helper"}}, false, codeStyle{width: 80})
	require.Contains(t, out, "(1) run")
	require.Contains(t, out, "└─uses─▶ (2) helper")
	require.NotContains(t, out, "calls")
}

func TestReviewMapGraph_ALoopSaysSoAndStops(t *testing.T) {
	out, _ := reviewMapGraph(graphStops("a.go", "a.go"), []mapNode{{Name: "ping", Uses: []int{1}}, {Name: "pong", Uses: []int{0}}}, true, codeStyle{width: 80})
	require.Contains(t, out, "└─calls─▶ (2) pong")
	require.Contains(t, out, "└─calls─▶ (1) ping", "the call back is drawn")
	require.Contains(t, out, "↺ back up this flow", "and named a loop, not opened again")
	require.Equal(t, 1, strings.Count(out, "Flow "), "one flow")
}

func TestReviewMapGraph_NarrowViewsDropTheColumn(t *testing.T) {
	out, _ := reviewMapGraph(graphStops("a/very/long/path/to/a/file.go", "b.go"), []mapNode{{Name: "run", Uses: []int{1}}, {Name: "helper"}}, true, codeStyle{width: 30})
	require.Contains(t, out, "(1) run  a/very/long/path/to/a/file.go:1", "the place follows the name")
}

func TestReviewMapGraph_NothingLinkedNoMap(t *testing.T) {
	out, targets := reviewMapGraph(graphStops("a.go", "b.go"), []mapNode{{Name: "a"}, {Name: "b"}}, true, codeStyle{width: 80})
	require.Empty(t, out)
	require.Empty(t, targets)
}
