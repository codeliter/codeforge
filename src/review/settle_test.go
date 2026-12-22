package review

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// settleReviewer answers reviews from outs in turn and checks of lone findings with check.
type settleReviewer struct {
	name           string
	outs           []string
	check          string
	reviews, calls *int
}

func (s settleReviewer) Name() string { return s.name }

func (s settleReviewer) Review(_ context.Context, brief string) (string, error) {
	if strings.Contains(brief, confirmNote) {
		*s.calls++
		return s.check, nil
	}
	i := min(*s.reviews, len(s.outs)-1)
	*s.reviews++
	return s.outs[i], nil
}

const (
	blockLine1 = `{"verdict":"fail","summary":"x","blocking":[{"file":"a.go","line":1,"what":"bad"}]}`
	blockTwo   = `{"verdict":"fail","summary":"x","blocking":[{"file":"a.go","line":1,"what":"bad"},{"file":"b.go","line":1,"what":"worse"}]}`
)

type settleRun struct {
	res          JuryResult
	s            Settlement
	xRuns, yRuns int
	xChecks      int
	yChecks      int
}

func runSettle(t *testing.T, xOuts []string, yOut, yCheck string, opts JuryOptions) settleRun {
	t.Helper()
	var r settleRun
	reviewers := []Reviewer{
		settleReviewer{"x", xOuts, pass, &r.xRuns, &r.xChecks},
		settleReviewer{"y", []string{yOut}, yCheck, &r.yRuns, &r.yChecks},
	}
	repo := repoWith(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "b.go"), []byte("package a\n"), 0o600))
	res, err := Jury(t.Context(), repo, "brief", reviewers, opts)
	require.NoError(t, err)
	r.res, r.s = Settle(t.Context(), repo, "brief", reviewers, res, opts)
	return r
}

func TestSettle_AFindingBothReviewersRaisedNeedsNoSettling(t *testing.T) {
	r := runSettle(t, []string{blockLine1}, blockLine1, pass, JuryOptions{})
	require.False(t, r.s.Ran)
	require.Equal(t, 1, r.xRuns, "no second run")
	require.Zero(t, r.yChecks, "no check")
	require.Len(t, r.res.Blocking, 2)
}

func TestSettle_ALoneFindingTheCheckRejectsIsDoubted(t *testing.T) {
	r := runSettle(t, []string{blockLine1, pass}, pass, pass, JuryOptions{})
	require.True(t, r.s.Ran)
	require.Equal(t, Settlement{Ran: true, Lone: 1, Doubted: 1}, r.s)
	require.Equal(t, 2, r.xRuns, "the first reviewer ran once more")
	require.Equal(t, 1, r.yChecks, "the other family checked x's finding")
	require.Zero(t, r.xChecks, "a reviewer never checks its own finding")
	require.Empty(t, r.res.Blocking)
	require.Len(t, r.res.Doubted, 1)
	require.True(t, r.res.Passed())
}

func TestSettle_ALoneFindingTheCheckConfirmsStays(t *testing.T) {
	r := runSettle(t, []string{blockLine1, pass}, pass, blockLine1, JuryOptions{})
	require.Equal(t, Settlement{Ran: true, Lone: 1, Confirmed: 1}, r.s)
	require.Equal(t, r.res.Blocking, r.res.Unrepeated, "only the check agreed, so a test decides")
	require.Len(t, r.res.Blocking, 1)
	require.False(t, r.res.Passed())
}

func TestSettle_ALoneFindingTheSecondRunFindsStays(t *testing.T) {
	r := runSettle(t, []string{blockLine1, blockLine1}, pass, pass, JuryOptions{})
	require.Equal(t, 1, r.s.Confirmed)
	require.Empty(t, r.res.Unrepeated)
	require.Empty(t, r.res.Doubted)
}

func TestSettle_NoUsableCheckKeepsTheFinding(t *testing.T) {
	r := runSettle(t, []string{blockLine1, pass}, pass, "the check ran out of steps", JuryOptions{})
	require.Equal(t, 1, r.s.Confirmed, "settling never drops a finding on missing evidence")
	require.Empty(t, r.res.Unrepeated, "no other model checked it, so a test alone must not take it off")
	require.Len(t, r.res.Blocking, 1)
}

func TestSettle_TheSecondRunAddsWhatBothMissed(t *testing.T) {
	r := runSettle(t, []string{blockLine1, blockTwo}, pass, pass, JuryOptions{})
	require.Equal(t, Settlement{Ran: true, Lone: 1, Confirmed: 1, Added: 1}, r.s)
	require.Len(t, r.res.Blocking, 1, "what only the second run found does not block")
	require.Len(t, r.res.Leads, 1)
	require.Contains(t, r.res.Leads[0].What, "x (second run): worse")
}

// lostReviewer returns no verdict for a review, like a juror that ran out of steps, but answers checks.
type lostReviewer struct {
	name   string
	check  string
	checks *int
}

func (l lostReviewer) Name() string { return l.name }

func (l lostReviewer) Review(_ context.Context, brief string) (string, error) {
	if strings.Contains(brief, confirmNote) {
		*l.checks++
		return l.check, nil
	}
	return "ran out of steps", nil
}

func TestSettle_OneVerdictIsEnoughToSettle(t *testing.T) {
	var xr, xc, yc int
	reviewers := []Reviewer{
		settleReviewer{"x", []string{blockLine1, pass}, pass, &xr, &xc},
		lostReviewer{"y", pass, &yc},
	}
	repo := repoWith(t)
	res, err := Jury(t.Context(), repo, "brief", reviewers, JuryOptions{})
	require.NoError(t, err, "a block stands without a quorum")
	res, s := Settle(t.Context(), repo, "brief", reviewers, res, JuryOptions{})
	require.Equal(t, Settlement{Ran: true, Lone: 1, Doubted: 1}, s)
	require.Equal(t, 1, yc, "the reviewer that gave no verdict still checks the finding")
	require.Empty(t, res.Blocking)
	require.False(t, res.Quorate(), "one verdict and a check still cannot pass")
}

func TestLimitFor(t *testing.T) {
	t.Cleanup(func() { SetModelLimits(nil); SetAgentLimit(0) })
	SetAgentLimit(3 * time.Minute)
	SetModelLimits(map[string]time.Duration{"slow/model": 270 * time.Second, "bare-model": 4 * time.Minute})
	tests := []struct {
		model string
		want  time.Duration
	}{
		{"slow/model", 270 * time.Second},
		{"fast/model", 3 * time.Minute},
		{"opencode-go/bare-model", 4 * time.Minute},
		{"deepseek/bare-model", 4 * time.Minute},
		{"bare-model-pro", 3 * time.Minute},
	}
	for _, tt := range tests {
		require.Equal(t, tt.want, LimitFor(tt.model), tt.model)
	}
	require.Equal(t, 270*time.Second, AgentLimit, "the panel runs to the longest limit")
	require.Equal(t, 270*time.Second+setupAndReserve, HardLimit)
	SetModelLimits(nil)
	require.Equal(t, 3*time.Minute, AgentLimit)
}

func TestSettle_SkipsWithoutTimeForARun(t *testing.T) {
	var xr, xc, yr, yc int
	reviewers := []Reviewer{
		settleReviewer{"x", []string{blockLine1}, pass, &xr, &xc},
		settleReviewer{"y", []string{pass}, pass, &yr, &yc},
	}
	repo := repoWith(t)
	res, err := Jury(t.Context(), repo, "brief", reviewers, JuryOptions{})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), MinRun)
	defer cancel()
	res, s := Settle(ctx, repo, "brief", reviewers, res, JuryOptions{})
	require.False(t, s.Ran)
	require.Equal(t, 1, s.Lone)
	require.Equal(t, 1, xr)
	require.Len(t, res.Blocking, 1, "the finding stays blocking")
}

func TestSettle_ARerunReplaysTheSettlementFromTheCache(t *testing.T) {
	opts := JuryOptions{Cache: &Cache{Dir: t.TempDir()}, CacheKey: func(r string) string { return CacheKey("tree", r) }, Now: time.Now()}
	first := runSettle(t, []string{blockLine1, pass}, pass, pass, opts)
	SaveVerdicts(first.res, opts)

	again := runSettle(t, []string{blockLine1, blockLine1}, pass, blockLine1, opts)
	require.Zero(t, again.xRuns+again.yRuns+again.yChecks, "every answer comes from the cache")
	require.Equal(t, first.s, again.s)
	require.Equal(t, first.res.Doubted, again.res.Doubted)
}
