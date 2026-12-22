package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// confirmNote turns a review brief into a check of other reviewers' findings. The verdict instructions still follow it,
// so the answer is a normal verdict whose blocking list holds the findings the checker agrees with.
const confirmNote = "\n\nOther reviewers raised the blocking findings below; only one of them raised each. Check each one against the code. " +
	"Put a finding in blocking, with its file and line, only when it is real and blocking; leave it out when it is wrong or minor. Report no other finding.\n"

// Settlement says what Settle did: how many findings only one reviewer raised, and what became of them.
type Settlement struct {
	Ran bool
	// Lone findings were raised by one reviewer only; Confirmed of them were found again or confirmed, Doubted were
	// rejected by the check and found by no second run. Added findings came from the second run alone and are leads.
	// Late findings of a follow-up round, on code the last round already reviewed, that no second run repeated: leads too.
	Lone, Confirmed, Doubted, Added, Late int
}

// lone is a grounded blocking finding only one reviewer raised.
type lone struct {
	vote int
	f    Finding
}

// Settle makes a jury's blocking list less a matter of chance. A model misses a real bug on one run and finds it on
// the next, and raises one that is not there now and then, so a finding only one reviewer raised is the jury's weakest
// evidence, and so is every finding of a jury where only one reviewer returned a verdict. When the reviewers disagree, two things run side by side: one more fresh review by the first reviewer,
// whose new findings are shown as leads that never block, and a check of each lone finding by a reviewer from another family than the one that
// raised it, since a model favours its own output. A lone finding that the second run also found, or the check
// confirmed, stays blocking; one the check rejected moves to Doubted. Without a usable answer, or without the time for
// one, a lone finding stays blocking: settling never drops a finding on missing evidence. Its own answers are cached like
// the jury's, so a rerun on the same tree settles the same way.
//
// A late finding (opts.Late) is held to more: a check nearly always agrees that an edge case is real, which says nothing
// about whether the next run would raise it, so only the second run raising it again keeps it blocking. Without that it
// is a lead. A lone reviewer's late findings are settled too, by the second run alone.
func Settle(ctx context.Context, repo, brief string, reviewers []Reviewer, res JuryResult, opts JuryOptions) (JuryResult, Settlement) {
	found := make([][]Finding, len(res.Votes))
	answered := 0
	for i, v := range res.Votes {
		if v.Err != nil || v.Cancelled || v.Verdict.Verdict == "" {
			continue
		}
		answered++
		for _, f := range v.Verdict.Blocking {
			if grounded(repo, f) {
				found[i] = append(found[i], f)
			}
		}
	}
	var lones []lone
	for i, fs := range found {
		for _, f := range fs {
			raisedElsewhere := false
			for j, other := range found {
				raisedElsewhere = raisedElsewhere || j != i && near(other, f)
			}
			if !raisedElsewhere {
				lones = append(lones, lone{i, f})
			}
		}
	}
	s := Settlement{Lone: len(lones)}
	// The lists are edited below; the caller's slices must not change under it.
	res.Blocking, res.Doubted, res.Leads = slices.Clone(res.Blocking), slices.Clone(res.Doubted), slices.Clone(res.Leads)
	// One verdict is enough to settle: when the other reviewer gave none, every finding is lone, and the other family's
	// check is the only second opinion they get.
	late := func(l lone) bool { return opts.Late != nil && opts.Late(l.f) }
	if answered == 0 || len(lones) == 0 || len(reviewers) < 2 && !slices.ContainsFunc(lones, late) {
		return res, s
	}
	if d, ok := ctx.Deadline(); ok && time.Until(d) < 2*MinRun {
		return res, s
	}
	s.Ran = true

	// Each lone finding is checked by the first reviewer that did not raise it; one call per checker covers all of its.
	checks := map[string][]Finding{}
	checkerOf := make([]string, len(lones))
	for k, l := range lones {
		for _, r := range reviewers {
			if r.Name() != res.Votes[l.vote].Reviewer {
				checkerOf[k] = r.Name()
				checks[r.Name()] = append(checks[r.Name()], l.f)
				break
			}
		}
	}

	type call struct {
		r     Reviewer
		key   string
		brief string
	}
	extraKey := "settle-extra:" + reviewers[0].Name()
	calls := []call{{reviewers[0], extraKey, brief}}
	for _, r := range reviewers {
		if fs := checks[r.Name()]; len(fs) > 0 {
			list := listFindings(fs)
			calls = append(calls, call{r, "settle-check:" + r.Name() + ":" + CacheKey(list), brief + confirmNote + list})
		}
	}
	votes := make([]Vote, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		votes[i].Reviewer = c.key
		if v, ok := cached(opts, c.key); ok {
			votes[i].Verdict, votes[i].Cached = v, true
			continue
		}
		wg.Go(func() {
			out, err := c.r.Review(ctx, c.brief)
			if err != nil {
				votes[i].Err, votes[i].Cancelled = err, ctx.Err() != nil
				return
			}
			votes[i].Verdict, votes[i].Err = ParseVerdict(out)
		})
	}
	wg.Wait()
	res.Settled = votes

	byKey := map[string]Vote{}
	for _, v := range votes {
		byKey[v.Reviewer] = v
	}
	usable := func(v Vote) bool { return v.Err == nil && v.Verdict.Verdict != "" }
	extra, extraOK := byKey[extraKey], usable(byKey[extraKey])
	var again []Finding
	if extraOK {
		for _, f := range extra.Verdict.Blocking {
			if grounded(repo, f) {
				again = append(again, f)
			}
		}
	}

	for k, l := range lones {
		check, checked := Vote{}, false
		if fs := checks[checkerOf[k]]; len(fs) > 0 {
			check = byKey["settle-check:"+checkerOf[k]+":"+CacheKey(listFindings(fs))]
			checked = usable(check)
		}
		// Kept when found again, confirmed, or when the check gave no usable answer to go on.
		rejected := checked && !near(check.Verdict.Blocking, l.f)
		once := extraOK && late(l)
		what := res.Votes[l.vote].Reviewer + ": " + l.f.What
		at := slices.IndexFunc(res.Blocking, func(b Finding) bool { return b.File == l.f.File && b.Line == l.f.Line && b.What == what })
		if near(again, l.f) || !rejected && !once {
			s.Confirmed++
			// Only one another model did check: a test alone never takes a blocker off.
			if extraOK && checked && !near(again, l.f) && at >= 0 {
				res.Unrepeated = append(res.Unrepeated, res.Blocking[at])
			}
			continue
		}
		to, note := &res.Doubted, ""
		if rejected {
			s.Doubted++
		} else {
			s.Late++
			to, note = &res.Leads, " (late: the last round reviewed this code without raising it, and a second run did not either)"
		}
		if at >= 0 {
			b := res.Blocking[at]
			b.What += note
			*to = append(*to, b)
			res.Blocking = slices.Delete(res.Blocking, at, at+1)
		}
	}
	for _, f := range again {
		if !slices.ContainsFunc(found, func(fs []Finding) bool { return near(fs, f) }) {
			s.Added++
			f.What = reviewers[0].Name() + " (second run): " + f.What
			res.Leads = append(res.Leads, f)
		}
	}
	slices.SortStableFunc(res.Unrepeated, compareFindings)
	slices.SortStableFunc(res.Blocking, compareFindings)
	slices.SortStableFunc(res.Doubted, compareFindings)
	slices.SortStableFunc(res.Leads, compareFindings)
	return res, s
}

// near reports whether fs holds a finding about the same place as f: the same file, within lineSlack lines.
func near(fs []Finding, f Finding) bool {
	return slices.ContainsFunc(fs, func(g Finding) bool { return g.File == f.File && abs(g.Line-f.Line) <= lineSlack })
}

func listFindings(fs []Finding) string {
	var b strings.Builder
	for _, f := range fs {
		fmt.Fprintf(&b, "- %s:%d %s\n", f.File, f.Line, f.What)
	}
	return b.String()
}
