package review

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWilson(t *testing.T) {
	lo, hi := Wilson(0, 0)
	require.InDelta(t, 0, lo, 1e-9)
	require.InDelta(t, 1, hi, 1e-9)

	lo, hi = Wilson(5, 5)
	require.InDelta(t, 0.566, lo, 1e-3, "five of five is still far from certain")
	require.InDelta(t, 1, hi, 1e-9)

	lo, hi = Wilson(50, 100)
	require.InDelta(t, 0.404, lo, 1e-3)
	require.InDelta(t, 0.596, hi, 1e-3)
}

func TestOutcomeAndAgree(t *testing.T) {
	require.Equal(t, "none", Outcome(Verdict{Verdict: "pass"}, ErrNoVerdict))
	require.Equal(t, "none", Outcome(Verdict{}, nil))
	require.Equal(t, "fail", Outcome(Verdict{Verdict: "fail"}, nil))

	require.True(t, Agree([]string{"fail", "fail", "fail"}))
	require.False(t, Agree([]string{"fail", "pass", "fail"}))
	require.False(t, Agree([]string{"pass", "none"}), "a run without a verdict is a different outcome")
}

func TestAgreement(t *testing.T) {
	require.InDelta(t, 1, Agreement(0, 10), 1e-9)
	require.InDelta(t, 1, Agreement(10, 10), 1e-9)
	require.InDelta(t, 1-2.0*5*5/90, Agreement(5, 10), 1e-9)
	require.InDelta(t, 0.8, Agreement(1, 10), 1e-9, "one run of ten disagrees with nine others")
}

func TestSignTest(t *testing.T) {
	require.InDelta(t, 1.0/512, SignTest(9, 0), 1e-12)
	require.InDelta(t, 10.0/512, SignTest(8, 1), 1e-12)
	require.InDelta(t, 1, SignTest(0, 0), 1e-12)
}

func TestSignedRank(t *testing.T) {
	require.InDelta(t, 1.0/32, SignedRank([]float64{0.1, 0.2, 0.3, 0.4, 0.5}), 1e-12)
	require.InDelta(t, 1, SignedRank([]float64{-0.1, -0.2, -0.3}), 1e-12)
	require.InDelta(t, 2.0/16, SignedRank([]float64{-0.1, 0.2, 0.3, 0.4, 0}), 1e-12, "the zero is dropped; W+ = 9 of 10")
	require.InDelta(t, 1, SignedRank(nil), 1e-12)
}

func TestFindingOverlap(t *testing.T) {
	a := []Finding{{File: "p.go", Line: 9}, {File: "q.go", Line: 1}}
	near := []Finding{{File: "p.go", Line: 11}}
	far := []Finding{{File: "p.go", Line: 40}}

	require.InDelta(t, 1, FindingOverlap(nil), 1e-9)
	require.InDelta(t, 1, FindingOverlap([][]Finding{nil, nil}), 1e-9, "two clean runs agree")
	require.InDelta(t, 0.5, FindingOverlap([][]Finding{a, near}), 1e-9, "a line a little off is the same finding")
	require.InDelta(t, 0, FindingOverlap([][]Finding{a, far}), 1e-9)
	require.InDelta(t, (0.5+0+0)/3, FindingOverlap([][]Finding{a, near, far}), 1e-9, "the mean over every pair")
}
