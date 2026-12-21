package review

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// distinctLines is a file of n distinct lines.
func distinctLines(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "line " + strconv.Itoa(i+1)
	}
	return out
}

func hashed(lines []string) map[string][]string {
	return map[string][]string{"a.go": lineHashes(strings.Join(lines, "\n"))}
}

func TestRoundLate(t *testing.T) {
	prev := Round{Lines: hashed(distinctLines(100)), Blocking: []Finding{{File: "a.go", Line: 80}}}
	// The fix adds five lines after line 20 and deletes line 60.
	fixed := append(append(append([]string{}, distinctLines(20)...), "new 1", "new 2", "new 3", "new 4", "new 5"), distinctLines(100)[20:]...)
	fixed = append(fixed[:64:64], fixed[65:]...)
	now := hashed(fixed)
	for name, tc := range map[string]struct {
		file string
		line int
		want bool
	}{
		"far from the fix, not raised before":        {"a.go", 45, true},
		"on a line the fix added":                    {"a.go", 22, false},
		"beside the fix":                             {"a.go", 30, false},
		"beside a line the fix deleted":              {"a.go", 66, false},
		"the earlier finding, moved down by the fix": {"a.go", 84, false},
		"at the top, untouched":                      {"a.go", 1, true},
		"a line past the end":                        {"a.go", 900, false},
		"a file the last round did not have":         {"b.go", 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, prev.Late(now, Finding{File: tc.file, Line: tc.line}))
		})
	}
	require.False(t, Round{}.Late(now, Finding{File: "a.go", Line: 45}), "a round saved without lines makes nothing late")
}

func TestFileLines_LeavesOutSecretsAndMissingFiles(t *testing.T) {
	repo := repoWith(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "server.pem"), []byte("x"), 0o600))
	got := FileLines(repo, []string{"a.go", "server.pem", "gone.go"})
	require.Contains(t, got, "a.go")
	require.Len(t, got, 1)
}

func lateOpts() JuryOptions { return JuryOptions{Late: func(Finding) bool { return true }} }

func TestSettle_ALateFindingBlocksOnlyWhenItRepeats(t *testing.T) {
	r := runSettle(t, []string{blockLine1, pass}, pass, blockLine1, lateOpts())
	require.Equal(t, Settlement{Ran: true, Lone: 1, Late: 1}, r.s, "the check agreeing it is real is not enough")
	require.True(t, r.res.Passed())
	require.Len(t, r.res.Leads, 1, "it is shown, never dropped")
	require.Contains(t, r.res.Leads[0].What, "late:")

	r = runSettle(t, []string{blockLine1, blockLine1}, pass, blockLine1, lateOpts())
	require.Equal(t, 1, r.s.Confirmed)
	require.False(t, r.res.Passed(), "the second run raised it again")

	r = runSettle(t, []string{blockLine1, "ran out of steps"}, pass, blockLine1, lateOpts())
	require.False(t, r.res.Passed(), "no second answer is missing evidence, so it stays blocking")

	r = runSettle(t, []string{blockLine1}, blockLine1, pass, lateOpts())
	require.False(t, r.res.Passed(), "both reviewers raised it")
}

func TestSettle_ALoneReviewersLateFindingGetsASecondRun(t *testing.T) {
	settle := func(outs []string, opts JuryOptions) (JuryResult, Settlement, int) {
		var runs, checks int
		reviewers := []Reviewer{settleReviewer{"x", outs, pass, &runs, &checks}}
		repo := repoWith(t)
		res, err := Jury(t.Context(), repo, "brief", reviewers, opts)
		require.NoError(t, err)
		res, s := Settle(t.Context(), repo, "brief", reviewers, res, opts)
		return res, s, runs
	}
	res, s, runs := settle([]string{blockLine1, pass}, lateOpts())
	require.True(t, res.Passed())
	require.Equal(t, 1, s.Late)
	require.Equal(t, 2, runs)

	res, _, runs = settle([]string{blockLine1, pass}, JuryOptions{})
	require.False(t, res.Passed(), "in a first round a small change is judged by its one reviewer, as before")
	require.Equal(t, 1, runs)
}
