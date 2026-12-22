//go:build eval

package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/effort"
)

// Stability check: does the same review of the same change reach the same verdict every time?
//
//	CODEFORGE_EVAL_MODEL=provider/model go test -tags eval ./src/review -run TestEvalStability -v -timeout 30m
//
// Optional: CODEFORGE_EVAL_BIN (default empryo on PATH), CODEFORGE_EVAL_RUNS (default 5 runs per case).
// It calls the real model, so it costs money. Every run is a fresh call with no verdict cache: a cached verdict would
// make k runs one sample. Per case it reports the outcomes, whether they all agree (pass^k) and how far the blocking
// findings overlap; in all, the share of cases that agree and recall, each with a 95% Wilson interval.

// TestEvalLargeStability repeats the gate's jury on the large cases, each run fresh and uncached:
//
//	CODEFORGE_EVAL_MODEL=provider/model CODEFORGE_EVAL_JURORS=provider/model go test -tags eval ./src/review -run TestEvalLargeStability -v -timeout 90m
//
// Optional: CODEFORGE_EVAL_CASES, CODEFORGE_EVAL_RUNS (default 5), CODEFORGE_EVAL_BIN. Every large case holds bugs, so
// the verdict alone says little; what matters is whether a run finds the same bugs as the last. A seeded defect is
// steady when it is found in every run or in none, and flaky when only some runs find it: a flaky defect is a gate that
// asks for a fix on one run and not on the next. It reports, never gates: the numbers are the baseline.
func TestEvalLargeStability(t *testing.T) {
	model := os.Getenv("CODEFORGE_EVAL_MODEL")
	if model == "" {
		t.Skip("set CODEFORGE_EVAL_MODEL=provider/model")
	}
	bin := cmpOr(os.Getenv("CODEFORGE_EVAL_BIN"), "empryo")
	runs := 5
	if v, err := strconv.Atoi(os.Getenv("CODEFORGE_EVAL_RUNS")); err == nil && v > 1 {
		runs = v
	}
	// CODEFORGE_EVAL_LIMIT (a Go duration) runs every reviewer on that clock, as review.time_limit does in the gate.
	if d, err := time.ParseDuration(os.Getenv("CODEFORGE_EVAL_LIMIT")); err == nil && d > 0 {
		defer SetAgentLimit(AgentLimit)
		SetAgentLimit(d)
	}
	// CODEFORGE_EVAL_MODEL_LIMITS (model=duration,...) gives named models their own clock, as review.time_limits does.
	if spec := os.Getenv("CODEFORGE_EVAL_MODEL_LIMITS"); spec != "" {
		limits := map[string]time.Duration{}
		for pair := range strings.SplitSeq(spec, ",") {
			m, v, _ := strings.Cut(pair, "=")
			d, err := time.ParseDuration(v)
			require.NoError(t, err, pair)
			limits[m] = d
		}
		defer SetModelLimits(nil)
		SetModelLimits(limits)
	}
	models := []string{model}
	if j := os.Getenv("CODEFORGE_EVAL_JURORS"); j != "" {
		models = append(models, strings.Split(j, ",")...)
	}
	cases := largeCases
	if only := os.Getenv("CODEFORGE_EVAL_CASES"); only != "" {
		cases = slices.DeleteFunc(slices.Clone(cases), func(c largeCase) bool { return !slices.Contains(strings.Split(only, ","), c.name) })
	}
	tier := TierRisky
	tier.Jury = false
	tier = tier.Timed()

	// arm is one way of reading a run: the jury's blocking list as it came, or after Settle.
	type arm struct {
		found, chances, spurious int
		agreement                []float64
		overlap                  []float64
	}
	// twice is the settled list held to repeating, as Round.Late does in a follow-up, had it applied to a first round.
	var off, on, tested, twice arm
	var settled Settlement
	var proved Proof
	provedDefects, provedOther, testsRead, refutedDefects := 0, 0, 0, 0
	// Proof tests start a sandbox of their own, which macOS refuses inside codeforge's work sandbox: run there, every
	// proof would fail and the eval would report fewer proved defects than the gate finds. CODEFORGE_EVAL_NO_PROOF=1
	// leaves proving out on purpose, so the jury and settling can be measured there too; the report then says so.
	var gorun GoRunner
	if os.Getenv("CODEFORGE_EVAL_NO_PROOF") == "" {
		skipInWorkSandbox(t, "proof tests start a sandbox of their own; run the eval from a terminal, or set CODEFORGE_EVAL_NO_PROOF=1")
		gorun = SandboxedGo(t.Context())
	}
	var mu sync.Mutex
	var report strings.Builder
	lost, leadsOnDefects, ran, unsettled := 0, 0, 0, 0
	pairs, lateAll, lateHeld, roundsAll, roundsHeld, roundsLeads := 0, 0, 0, 0, 0, 0
	// outcomes counts how each reviewer's run in the jury ended, to tell why settling did not run.
	outcomes := map[string]int{}
	// spent adds up each model's calls and tokens, review and settling alike, to price a reviewer per gate run.
	spent := map[string]*effort.Usage{}
	sink := func(u effort.Usage) {
		mu.Lock()
		defer mu.Unlock()
		s := spent[u.Model]
		if s == nil {
			s = &effort.Usage{Model: u.Model}
			spent[u.Model] = s
		}
		s.Steps++
		s.Input, s.CacheRead, s.CacheWrite, s.Output = s.Input+u.Input, s.CacheRead+u.CacheRead, s.CacheWrite+u.CacheWrite, s.Output+u.Output
		s.Reasoning, s.Cost = s.Reasoning+u.Reasoning, s.Cost+u.Cost
	}
	// The cases run side by side: each waits on models, and one after another they take twice as long.
	t.Run("cases", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				dir, defects, ok := buildLargeRepo(t, c)
				if !ok {
					return
				}
				l, err := LoadLocal(t.Context(), dirRunner{dir: dir})
				require.NoError(t, err)
				brief := PromptLocal(l, tier, nil) + Pack(t.Context(), ExecRunner{}, dir, l, tier)

				offB, onB, leads, testB := make([][]Finding, runs), make([][]Finding, runs), make([][]Finding, runs), make([][]Finding, runs)
				repeatB := make([][]Finding, runs)
				done := make([]bool, runs)
				var wg sync.WaitGroup
				for i := range runs {
					wg.Go(func() {
						rs := make([]Reviewer, len(models))
						for k, m := range models {
							jt := tier
							// CODEFORGE_EVAL_JUROR_FULL=1 runs the second opinions at the reviewer's tier, as before Juror.
							if k > 0 && os.Getenv("CODEFORGE_EVAL_JUROR_FULL") == "" {
								jt = tier.Juror()
								// CODEFORGE_EVAL_JUROR_EFFORT tries another effort for the second opinions.
								if e := os.Getenv("CODEFORGE_EVAL_JUROR_EFFORT"); e != "" {
									jt.Effort = e
								}
							}
							rs[k] = EmpryoReviewer{Bin: bin, Model: m, Dir: dir, Tier: jt, Sink: sink}
						}
						ctx, cancel := context.WithTimeout(t.Context(), AgentLimit)
						res, jerr := Jury(ctx, dir, brief, rs, JuryOptions{Now: time.Now()})
						cancel()
						mu.Lock()
						for _, v := range res.Votes {
							outcomes[v.Reviewer+": "+voteOutcome(v)]++
						}
						mu.Unlock()
						if jerr != nil {
							t.Logf("%s run %d: %v", c.name, i, jerr)
							return
						}
						// Settle edits the blocking list in place, so the jury's own list is copied first.
						offB[i] = slices.Clone(res.Blocking)
						sctx, scancel := context.WithTimeout(t.Context(), AgentLimit)
						res, s := Settle(sctx, dir, brief, rs, res, JuryOptions{Now: time.Now()})
						scancel()
						// Prove reads the settled result on its own clock, as the gate does after settling.
						pctx, pcancel := context.WithTimeout(t.Context(), AgentLimit+2*proofTimeout)
						res.Suspects = Suspects(res.Should, l.Diff)
						pres, pr := Prove(pctx, dir, "main", brief, rs[0], gorun, res, JuryOptions{Now: time.Now()})
						pcancel()
						if pr.Answer != "" {
							t.Logf("%s run %d: no proof test read from: %q", c.name, i, pr.Answer)
						}
						for _, pt := range pr.Tests {
							t.Logf("%s run %d: proof %s %s head %s base %s: %q", c.name, i, pt.File, pt.Name, pt.Head, pt.Base, pt.Output)
						}
						onB[i], leads[i], testB[i], done[i] = res.Blocking, res.Leads, pres.Blocking, true
						repeatB[i] = repeated(res)
						// What a test shows the change broke blocks in a second round too, however few runs raised it.
						for _, pt := range pr.Tests {
							k := slices.IndexFunc(pres.Blocking, func(f Finding) bool { return strings.Contains(f.What, "(proven: "+pt.Name+" ") })
							if k >= 0 && pt.Base == testPasses && !near(repeatB[i], pres.Blocking[k]) {
								repeatB[i] = append(repeatB[i], pres.Blocking[k])
							}
						}
						mu.Lock()
						proved.Tried, proved.Written, proved.Proven = proved.Tried+pr.Tried, proved.Written+pr.Written, proved.Proven+pr.Proven
						proved.Refuted, proved.Shown = proved.Refuted+pr.Refuted, proved.Shown+pr.Shown
						testsRead += len(pr.Tests)
						settled.Lone, settled.Confirmed, settled.Doubted, settled.Added = settled.Lone+s.Lone, settled.Confirmed+s.Confirmed, settled.Doubted+s.Doubted, settled.Added+s.Added
						if !s.Ran {
							unsettled += s.Lone
						}
						mu.Unlock()
					})
				}
				wg.Wait()
				// The totals below are shared between the cases.
				mu.Lock()
				defer mu.Unlock()
				// A run without a verdict says nothing about agreement; counting it as an empty list would look like agreement.
				keep := func(fs [][]Finding) [][]Finding {
					var out [][]Finding
					for i, f := range fs {
						if done[i] {
							out = append(out, f)
						}
					}
					return out
				}
				offB, onB, leads, testB, repeatB = keep(offB), keep(onB), keep(leads), keep(testB), keep(repeatB)
				n := len(offB)
				// Two runs stand in for two rounds: what run j blocks on and run i did not is what a second round would raise
				// late, after every finding of the first was fixed. Round.Late holds those to repeating.
				for i := range n {
					for j := range n {
						if i == j {
							continue
						}
						pairs++
						all, held := lateIn(testB[i], onB[j]), lateIn(testB[i], repeatB[j])
						lateAll, lateHeld = lateAll+all, lateHeld+held
						roundsLeads += boolInt(lateIn(slices.Concat(testB[i], leads[i]), repeatB[j]) > 0)
						roundsAll, roundsHeld = roundsAll+boolInt(all > 0), roundsHeld+boolInt(held > 0)
					}
				}
				if n < 2 {
					fmt.Fprintf(&report, "\n%-16s fewer than two runs returned a verdict, case left out", c.name)
					return
				}
				ran++

				hitsOff, hitsOn, hitsTest := make([]int, len(defects)), make([]int, len(defects)), make([]int, len(defects))
				hitsTwice := make([]int, len(defects))
				for i := range n {
					so, sn, st := ScoreBlocking(defects, offB[i]), ScoreBlocking(defects, onB[i]), ScoreBlocking(defects, testB[i])
					sr := ScoreBlocking(defects, repeatB[i])
					twice.found, twice.chances, twice.spurious = twice.found+len(sr.Found), twice.chances+len(defects), twice.spurious+sr.Spurious
					tested.found, tested.chances, tested.spurious = tested.found+len(st.Found), tested.chances+len(defects), tested.spurious+st.Spurious
					provedDefects += len(st.Found) - len(sn.Found)
					provedOther += st.Spurious - sn.Spurious
					off.found, on.found = off.found+len(so.Found), on.found+len(sn.Found)
					off.chances, on.chances = off.chances+len(defects), on.chances+len(defects)
					off.spurious, on.spurious = off.spurious+so.Spurious, on.spurious+sn.Spurious
					lead := ScoreBlocking(defects, leads[i])
					for k, d := range defects {
						hitsOff[k] += boolInt(slices.Contains(so.Found, d.Name))
						hitsOn[k] += boolInt(slices.Contains(sn.Found, d.Name))
						hitsTwice[k] += boolInt(slices.Contains(sr.Found, d.Name))
						hitsTest[k] += boolInt(slices.Contains(st.Found, d.Name))
						lost += boolInt(slices.Contains(so.Found, d.Name) && !slices.Contains(sn.Found, d.Name))
						refutedDefects += boolInt(slices.Contains(sn.Found, d.Name) && !slices.Contains(st.Found, d.Name))
						leadsOnDefects += boolInt(!slices.Contains(sn.Found, d.Name) && slices.Contains(lead.Found, d.Name))
					}
				}
				for k := range defects {
					off.agreement = append(off.agreement, Agreement(hitsOff[k], n))
					on.agreement = append(on.agreement, Agreement(hitsOn[k], n))
					twice.agreement = append(twice.agreement, Agreement(hitsTwice[k], n))
					tested.agreement = append(tested.agreement, Agreement(hitsTest[k], n))
				}
				oo, no, to := FindingOverlap(offB), FindingOverlap(onB), FindingOverlap(testB)
				twice.overlap = append(twice.overlap, FindingOverlap(repeatB))
				off.overlap, on.overlap, tested.overlap = append(off.overlap, oo), append(on.overlap, no), append(tested.overlap, to)
				fmt.Fprintf(&report, "\n%-16s %d/%d runs  finding overlap %.2f -> %.2f -> %.2f  runs finding each defect off %v on %v tested %v", c.name, n, runs, oo, no, to, hitsOff, hitsOn, hitsTest)
			})
		}
	})
	if ran == 0 {
		t.Log(report.String())
		t.Skip("no case had two runs with a verdict")
	}

	// Paired: both arms read the same jury runs, so the only difference between them is Settle.
	diffs := make([]float64, len(on.overlap))
	wins, losses := 0, 0
	for i := range diffs {
		diffs[i] = on.overlap[i] - off.overlap[i]
		wins, losses = wins+boolInt(diffs[i] > 0), losses+boolInt(diffs[i] < 0)
	}
	mean := func(xs []float64) float64 {
		s := 0.0
		for _, x := range xs {
			s += x
		}
		return s / float64(max(len(xs), 1))
	}
	fmt.Fprintf(&report, "\nreviewers %v, %d runs a case, %d cases; settling found %d lone findings: kept %d, doubted %d, %d new leads",
		models, runs, ran, settled.Lone, settled.Confirmed, settled.Doubted, settled.Added)
	fmt.Fprintf(&report, "\nfinding overlap     off %.3f  on %.3f  better in %d, worse in %d cases; sign test p=%.4f, signed-rank p=%.4f (one-sided)",
		mean(off.overlap), mean(on.overlap), wins, losses, SignTest(wins, losses), SignedRank(diffs))
	tdiffs := make([]float64, len(tested.overlap))
	twins, tlosses := 0, 0
	for i := range tdiffs {
		tdiffs[i] = tested.overlap[i] - on.overlap[i]
		twins, tlosses = twins+boolInt(tdiffs[i] > 0), tlosses+boolInt(tdiffs[i] < 0)
	}
	fmt.Fprintf(&report, "\nwith tests          on %.3f  tested %.3f  better in %d, worse in %d cases; sign test p=%.4f, signed-rank p=%.4f (one-sided)",
		mean(on.overlap), mean(tested.overlap), twins, tlosses, SignTest(twins, tlosses), SignedRank(tdiffs))
	fmt.Fprintf(&report, "\ndefect agreement    off %.3f  on %.3f  tested %.3f  (share of run pairs that agree on each seeded defect)", mean(off.agreement), mean(on.agreement), mean(tested.agreement))
	fmt.Fprintf(&report, "\nheld to repeating   overlap %.3f  defect agreement %.3f", mean(twice.overlap), mean(twice.agreement))
	fmt.Fprintf(&report, "\nproofs: %d tests show a bug in new code", proved.Shown)
	fmt.Fprintf(&report, "\nproofs: tests asked for %d findings, %d read, %d compiled, %d proven; proven seeded defects %d, proven other blockers %d",
		proved.Tried, testsRead, proved.Written, proved.Proven, provedDefects, provedOther)
	fmt.Fprintf(&report, "\ntests took %d blockers off, %d of them seeded defects", proved.Refuted, refutedDefects)
	for _, a := range []struct {
		name string
		arm  arm
	}{{"off   ", off}, {"on    ", on}, {"tested", tested}, {"twice ", twice}} {
		lo, hi := Wilson(a.arm.found, a.arm.chances)
		fmt.Fprintf(&report, "\nrecall %s %.3f (%d/%d, 95%% CI %.2f-%.2f)  other blockers %d", a.name, float64(a.arm.found)/float64(max(a.arm.chances, 1)), a.arm.found, a.arm.chances, lo, hi, a.arm.spurious)
	}
	fmt.Fprintf(&report, "\nseeded defects settling doubted: %d; seeded defects a lead found that blocking missed: %d", lost, leadsOnDefects)
	fmt.Fprintf(&report, "\nlone findings settling did not run on: %d", unsettled)
	fmt.Fprintf(&report, "\nlate blockers       a second round raises one in %d/%d run pairs (%.2f a pair); held to repeating, in %d/%d (%.2f a pair)",
		roundsAll, pairs, float64(lateAll)/float64(max(pairs, 1)), roundsHeld, pairs, float64(lateHeld)/float64(max(pairs, 1)))
	fmt.Fprintf(&report, "\nlate blockers       had the first round's leads been fixed as well: in %d/%d", roundsLeads, pairs)
	for _, m := range slices.Sorted(maps.Keys(spent)) {
		s := spent[m]
		fmt.Fprintf(&report, "\ntokens %-40s %d calls, per call: %d input + %d cache read + %d cache write + %d output (%d reasoning); engine cost %.4f", m, s.Steps,
			s.Input/s.Steps, s.CacheRead/s.Steps, s.CacheWrite/s.Steps, s.Output/s.Steps, s.Reasoning/s.Steps, s.Cost)
	}
	if gorun == nil {
		report.WriteString("\nproving was off, so the tested figures only repeat the settled ones")
	}
	keys := slices.Sorted(maps.Keys(outcomes))
	for _, k := range keys {
		fmt.Fprintf(&report, "\njuror run %-70s %d", k, outcomes[k])
	}
	t.Log(report.String())

	// CODEFORGE_EVAL_RECORD=testdata/stability.json compares with the measurement there and, when no worse, replaces it.
	record := os.Getenv("CODEFORGE_EVAL_RECORD")
	if record == "" {
		return
	}
	require.NotNil(t, gorun, "a measurement on record needs the proofs the gate runs")
	for _, m := range models {
		require.GreaterOrEqual(t, float64(outcomes[m+": verdict"])/float64(max(ran*runs, 1)), minRecordedVerdicts, "%s gave too few verdicts (a rate limit, an empty balance) for this to measure the panel", m)
	}
	now := Stability{Fingerprint: Fingerprint(), Models: models, Cases: ran, Runs: runs,
		Recall: round2(float64(tested.found) / float64(max(tested.chances, 1))), Agreement: round2(mean(tested.agreement)),
		Overlap: round2(mean(tested.overlap)), Late: round2(float64(roundsHeld) / float64(max(pairs, 1)))}
	if was, err := LoadStability(record); err == nil {
		require.NoError(t, now.Compare(was))
	}
	raw, err := json.MarshalIndent(now, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(record), 0o750))
	require.NoError(t, os.WriteFile(record, append(raw, '\n'), 0o600))
}

// minRecordedVerdicts is the share of its runs each reviewer must have answered: a panel that was one model short most of
// the time measures that model.
const minRecordedVerdicts = 0.75

func round2(x float64) float64 { return math.Round(x*100) / 100 }

// repeated are the blocking findings of a settled run that a late finding's rule would keep: raised by two reviewers or by
// the second run, or all of them when no second run gave an answer to go on.
func repeated(res JuryResult) []Finding {
	var again []Finding
	answered := false
	for _, v := range res.Settled {
		if strings.HasPrefix(v.Reviewer, "settle-extra:") && v.Err == nil && v.Verdict.Verdict != "" {
			again, answered = v.Verdict.Blocking, true
		}
	}
	if !answered {
		return res.Blocking
	}
	return slices.DeleteFunc(slices.Clone(res.Blocking), func(f Finding) bool {
		raised := 0
		for _, v := range res.Votes {
			raised += boolInt(v.Err == nil && near(v.Verdict.Blocking, f))
		}
		return raised < 2 && !near(again, f)
	})
}

// lateIn counts the findings of next that are near none of first.
func lateIn(first, next []Finding) int {
	n := 0
	for _, f := range next {
		n += boolInt(!near(first, f))
	}
	return n
}

// voteOutcome names how one juror's run ended, short enough to count: a verdict, or the kind of failure.
func voteOutcome(v Vote) string {
	switch {
	case v.Cancelled:
		return "cancelled"
	case errors.Is(v.Err, ErrNoVerdict):
		return "no verdict"
	case errors.Is(v.Err, context.DeadlineExceeded), v.Err != nil && strings.Contains(v.Err.Error(), "signal: killed"):
		return "out of time"
	case v.Err != nil && (strings.Contains(v.Err.Error(), "429") || strings.Contains(v.Err.Error(), "usage limit")):
		return "rate limited"
	case v.Err != nil:
		msg := v.Err.Error()
		return "error: " + msg[:min(len(msg), 50)]
	case v.Verdict.Verdict == "":
		return "empty"
	default:
		return "verdict"
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// minAgreement is the share of cases whose every run must reach the same verdict.
const minAgreement = 0.9

func TestEvalStability(t *testing.T) {
	model := os.Getenv("CODEFORGE_EVAL_MODEL")
	if model == "" {
		t.Skip("set CODEFORGE_EVAL_MODEL=provider/model")
	}
	bin := os.Getenv("CODEFORGE_EVAL_BIN")
	if bin == "" {
		bin = "empryo"
	}
	runs := 5
	if v, err := strconv.Atoi(os.Getenv("CODEFORGE_EVAL_RUNS")); err == nil && v > 1 {
		runs = v
	}

	tier := TierStandard.Timed()
	tier.Jury = false
	var report strings.Builder
	agreed, found, defects := 0, 0, 0
	for _, c := range recallCases {
		dir := buildRepo(t, c)
		l, err := LoadLocal(t.Context(), dirRunner{dir: dir})
		require.NoError(t, err)
		brief := PromptLocal(l, tier, nil) + Pack(t.Context(), ExecRunner{}, dir, l, tier)

		outcomes := make([]string, runs)
		blocking := make([][]Finding, runs)
		var wg sync.WaitGroup
		for i := range runs {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
				defer cancel()
				out, rerr := EmpryoReviewer{Bin: bin, Model: model, Dir: dir, Tier: tier}.Review(ctx, brief)
				v, perr := ParseVerdict(out)
				outcomes[i], blocking[i] = Outcome(v, perr), v.Blocking
				if perr != nil {
					t.Logf("%-24s run %d: no verdict (%v, %v)", c.name, i, rerr, perr)
				}
			})
		}
		wg.Wait()

		for _, b := range blocking {
			found += len(ScoreBlocking(c.defects, b).Found)
			defects += len(c.defects)
		}
		same := Agree(outcomes)
		if same {
			agreed++
		}
		fmt.Fprintf(&report, "\n%-24s outcomes %v agree %v finding overlap %.2f", c.name, outcomes, same, FindingOverlap(blocking))
	}

	lo, hi := Wilson(agreed, len(recallCases))
	fmt.Fprintf(&report, "\npass^%d %d/%d cases (95%% CI %.2f-%.2f)", runs, agreed, len(recallCases), lo, hi)
	if defects > 0 {
		// Runs of one case are not independent, so this interval is narrower than the truth; it is a floor on doubt.
		rlo, rhi := Wilson(found, defects)
		fmt.Fprintf(&report, "\nrecall %.2f (%d/%d, 95%% CI %.2f-%.2f)", float64(found)/float64(defects), found, defects, rlo, rhi)
	}
	t.Log(report.String())

	require.GreaterOrEqual(t, float64(agreed)/float64(len(recallCases)), minAgreement,
		"at least %.0f%% of cases must reach the same verdict on every run", minAgreement*100)
}
