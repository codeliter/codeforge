package review

import (
	"cmp"
	"math"
	"slices"
)

// Stability measures how far repeated reviews of one change agree. A model is not deterministic, even at temperature 0,
// so the same brief can pass on one run and block on the next; these numbers say how often.

// wilsonZ is the normal quantile of a two-sided 95% interval.
const wilsonZ = 1.96

// Wilson returns the 95% Wilson score interval for k successes in n trials. Unlike the plain k/n with a normal
// error, it stays inside [0, 1] and is honest at the small n an eval can afford.
func Wilson(k, n int) (lo, hi float64) {
	if n <= 0 {
		return 0, 1
	}
	p, nf, z2 := float64(k)/float64(n), float64(n), wilsonZ*wilsonZ
	shrink := 1 + z2/nf
	mid := (p + z2/(nf+nf)) / shrink
	half := wilsonZ * math.Sqrt(p*(1-p)/nf+z2/(nf*nf)/4) / shrink
	return max(0, mid-half), min(1, mid+half)
}

// Outcome names what one run decided: its verdict, or "none" when it returned no readable verdict.
func Outcome(v Verdict, err error) string {
	if err != nil || v.Verdict == "" {
		return "none"
	}
	return v.Verdict
}

// Agree reports whether every run reached the same outcome. It is the per-case pass^k of tau-bench: one flipped
// verdict in k runs is a gate that cannot be trusted on that change.
func Agree(outcomes []string) bool {
	for _, o := range outcomes {
		if o != outcomes[0] {
			return false
		}
	}
	return true
}

// FindingOverlap is the mean Jaccard similarity of the blocking findings of every pair of runs. Two findings are the
// same when they name the same file within lineSlack lines. Runs that both found nothing agree fully.
func FindingOverlap(runs [][]Finding) float64 {
	pairs, sum := 0, 0.0
	for i := range runs {
		for j := i + 1; j < len(runs); j++ {
			pairs++
			sum += jaccard(runs[i], runs[j])
		}
	}
	if pairs == 0 {
		return 1
	}
	return sum / float64(pairs)
}

func jaccard(a, b []Finding) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	used := make([]bool, len(b))
	matched := 0
	for _, f := range a {
		for j, g := range b {
			if !used[j] && f.File == g.File && abs(f.Line-g.Line) <= lineSlack {
				used[j] = true
				matched++
				break
			}
		}
	}
	return float64(matched) / float64(len(a)+len(b)-matched)
}

// pairOf is two: a pair of runs, the two sides of a sign, the two ends of a tie.
const pairOf = 2

// Agreement is the share of pairs of n runs that agree on whether a defect was found, given it was found in h of them:
// 1 when every run or none found it, lowest when half did.
func Agreement(h, n int) float64 {
	if n <= 1 {
		return 1
	}
	return 1 - float64(h*(n-h))/float64(n*(n-1)/pairOf)
}

// SignTest is the one-sided exact p-value that wins of wins+losses paired comparisons favour one side by chance alone.
// Ties carry no evidence and are left out by the caller.
func SignTest(wins, losses int) float64 {
	n := wins + losses
	p := 0.0
	for k := wins; k <= n; k++ {
		p += binom(n, k)
	}
	return p / math.Pow(pairOf, float64(n))
}

func binom(n, k int) float64 {
	r := 1.0
	for i := 1; i <= k; i++ {
		r = r * float64(n-k+i) / float64(i)
	}
	return r
}

// SignedRank is the one-sided exact p-value of the Wilcoxon signed-rank test that the paired differences d are above
// zero. Zeros are dropped; tied magnitudes share their mean rank. It enumerates every sign pattern, so it suits the
// handful of cases an eval has, not thousands.
func SignedRank(d []float64) float64 {
	var nz []float64
	for _, x := range d {
		if x != 0 {
			nz = append(nz, x)
		}
	}
	n := len(nz)
	if n == 0 {
		return 1
	}
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int { return cmp.Compare(math.Abs(nz[a]), math.Abs(nz[b])) })
	rank := make([]float64, n)
	for i := 0; i < n; {
		j := i
		for j+1 < n && math.Abs(nz[idx[j+1]]) == math.Abs(nz[idx[i]]) {
			j++
		}
		for k := i; k <= j; k++ {
			rank[idx[k]] = float64(i+j)/pairOf + 1
		}
		i = j + 1
	}
	observed := 0.0
	for i, x := range nz {
		if x > 0 {
			observed += rank[i]
		}
	}
	atLeast := 0
	for mask := range 1 << n {
		w := 0.0
		for i := range n {
			if mask&(1<<i) != 0 {
				w += rank[i]
			}
		}
		if w >= observed-1e-9 {
			atLeast++
		}
	}
	return float64(atLeast) / float64(int(1)<<n)
}

func abs(n int) int {
	return max(n, -n)
}
