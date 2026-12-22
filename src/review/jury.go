package review

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

var ErrNoQuorum = errors.New("review: too few reviewers returned a verdict")

const retryNote = "\n\nYour previous answer to this review ended without a valid final json verdict block, so it could not be used. " +
	"Review again, keep the prose to a few lines, and end with exactly one fenced json block."

// Reviewer runs one independent review and returns its raw answer.
type Reviewer interface {
	Name() string
	Review(ctx context.Context, brief string) (string, error)
}

type Vote struct {
	Reviewer  string
	Verdict   Verdict
	Err       error
	Cached    bool
	Cancelled bool
	CacheErr  error
}

// JuryOptions makes the jury cheap: cached verdicts are reused, and a grounded block can end the run early.
type JuryOptions struct {
	Cache     *Cache
	CacheKey  func(reviewer string) string
	StopEarly bool
	Now       time.Time
	// OnHit, when set, is told of every answer taken from the cache, by the name it was cached under.
	OnHit func(name string, v Verdict)
	// Late, when set, reports a finding on code the last round already reviewed without raising it (see Round.Late);
	// Settle lets one block only when it repeats.
	Late func(Finding) bool
}

type JuryResult struct {
	Votes      []Vote
	Blocking   []Finding
	Unverified []Finding
	Should     []Finding
	// Doubted are lone blocking findings Settle moved off the blocking list: the other family's check rejected them and
	// no second run found them.
	Doubted []Finding
	// Leads are blocking findings only Settle's second run raised, and late ones a follow-up round raised once. One more
	// sample finds a missed bug now and then, but counting it would make the blocking list vary more from run to run, so
	// it is shown and blocks only when Prove's test shows the change broke it.
	Leads []Finding
	// Unrepeated are the blocking findings one reviewer raised, the second run did not raise again and the check let stand:
	// the ones Prove's tests decide. They are in Blocking too.
	Unrepeated []Finding
	// Suspects are should findings on changed condition lines, which Prove also tries; see Suspects.
	Suspects []Finding
	// Settled are Settle's own calls, cached by SaveVerdicts like the votes so a rerun settles the same way.
	Settled []Vote
}

// WithTests marks a result whose changed packages were verified by running their tests.
func (r JuryResult) WithTests() bool {
	return slices.ContainsFunc(r.Blocking, func(f Finding) bool { return strings.HasPrefix(f.What, "the repository's own tests") })
}

func (r JuryResult) Passed() bool {
	return len(r.Blocking) == 0
}

// Jury runs every reviewer in parallel and fails on any Blocking finding that is grounded in the repository.
// One reviewer is enough to block; a quorum of verdicts is needed to pass.
func Jury(ctx context.Context, repo, brief string, reviewers []Reviewer, opts JuryOptions) (JuryResult, error) {
	votes := make([]Vote, len(reviewers))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Cache hits are resolved before any reviewer starts, so the goroutines below are the only writers.
	for i, rv := range reviewers {
		votes[i].Reviewer = rv.Name()
		if v, ok := cached(opts, rv.Name()); ok {
			votes[i].Verdict, votes[i].Cached = v, true
		}
	}
	if opts.StopEarly && slices.ContainsFunc(votes, func(v Vote) bool { return v.Cached && hasGroundedBlock(repo, v.Verdict) }) {
		cancel()
	}

	var wg sync.WaitGroup
	for i, rv := range reviewers {
		if votes[i].Cached || ctx.Err() != nil {
			continue
		}

		wg.Go(func() {
			out, err := rv.Review(ctx, brief)
			// One retry in all per reviewer, for either kind of failure: a run the engine failed outright with nothing to
			// show and room left, or (below) a run that ended without a readable verdict. The engine sometimes fails at
			// once for reasons that are gone a moment later, and a review without a verdict is worth nothing.
			retried := false
			if err != nil && retryableRun(ctx, out, err) {
				retried = true
				out, err = rv.Review(ctx, brief)
			}
			if err != nil {
				votes[i].Err, votes[i].Cancelled = err, ctx.Err() != nil
				return
			}

			votes[i].Verdict, votes[i].Err = ParseVerdict(out)
			// A review that ended without a readable verdict is paid for and worth nothing, and rerunning the whole
			// gate costs far more than asking this one reviewer again. Once, and never after a cancel or a real error.
			if errors.Is(votes[i].Err, ErrNoVerdict) && ctx.Err() == nil && !retried {
				retry, rerr := rv.Review(ctx, brief+retryNote)
				if rerr != nil {
					votes[i].Err, votes[i].Cancelled = rerr, ctx.Err() != nil
					return
				}
				out = retry
				votes[i].Verdict, votes[i].Err = ParseVerdict(out)
			}
			if votes[i].Err != nil {
				votes[i].Err = fmt.Errorf("%w; answer ended with: %q", votes[i].Err, tail(out))
				return
			}
			if opts.StopEarly && hasGroundedBlock(repo, votes[i].Verdict) {
				cancel()
			}
		})
	}
	wg.Wait()

	res := JuryResult{Votes: votes}
	ok := 0
	for i, v := range votes {
		if !v.Cached && v.Err == nil && v.Verdict.Verdict == "" {
			votes[i].Cancelled = true
			continue
		}
		if v.Err != nil {
			continue
		}
		ok++
		for _, f := range v.Verdict.Blocking {
			f.What = v.Reviewer + ": " + f.What
			if grounded(repo, f) {
				res.Blocking = append(res.Blocking, f)
				continue
			}
			res.Unverified = append(res.Unverified, f)
		}
		for _, f := range v.Verdict.Should {
			res.Should = append(res.Should, Finding{File: f.File, Line: f.Line, What: v.Reviewer + ": " + f.What})
		}
	}

	// Reviewers list findings in whatever order they wrote them; a fixed order makes the same verdicts read the same.
	for _, fs := range [][]Finding{res.Blocking, res.Unverified, res.Should} {
		slices.SortStableFunc(fs, compareFindings)
	}
	if ok < quorum(len(reviewers)) && res.Passed() {
		return res, fmt.Errorf("%w: %d of %d", ErrNoQuorum, ok, len(reviewers))
	}
	return res, nil
}

// retryableRun reports whether a failed run is worth one more try: the engine itself failed and produced nothing, nothing
// cancelled the review, and there is room left for a fresh run to finish. A run that used up its time leaves no room,
// and one that ended with partial text (a step limit) is not repeated here.
func retryableRun(ctx context.Context, out string, err error) bool {
	if !errors.Is(err, errEmpryoRun) || strings.TrimSpace(out) != "" || ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= 2*MinRun
}

// SaveVerdicts caches fresh verdicts. The caller runs it only after confirming the reviewed tree did not change,
// so a verdict about one tree is never stored under another tree's fingerprint.
func SaveVerdicts(res JuryResult, opts JuryOptions) {
	if opts.Cache == nil || opts.CacheKey == nil {
		return
	}
	for _, votes := range [][]Vote{res.Votes, res.Settled} {
		for i, v := range votes {
			if v.Cached || v.Err != nil || v.Cancelled || v.Verdict.Verdict == "" {
				continue
			}
			// A cache write failure only costs a re-review next time; it must not fail the gate.
			if err := opts.Cache.Put(opts.CacheKey(v.Reviewer), v.Verdict, opts.Now); err != nil {
				votes[i].CacheErr = err
			}
		}
	}
}

func tail(s string) string {
	const shown = 200
	s = strings.TrimSpace(s)
	if len(s) <= shown {
		return s
	}
	return "…" + s[len(s)-shown:]
}

func cached(opts JuryOptions, name string) (Verdict, bool) {
	if opts.Cache == nil || opts.CacheKey == nil {
		return Verdict{}, false
	}
	v, ok := opts.Cache.Get(opts.CacheKey(name), opts.Now)
	if ok && opts.OnHit != nil {
		opts.OnHit(name, v)
	}
	return v, ok
}

func hasGroundedBlock(repo string, v Verdict) bool {
	return slices.ContainsFunc(v.Blocking, func(f Finding) bool { return grounded(repo, f) })
}

// Quorate reports whether enough reviewers returned a verdict for the result to pass. Jury checks it before a pass;
// Settle can turn a block into a pass afterwards, so a caller that settles checks it again.
func (r JuryResult) Quorate() bool {
	ok := 0
	for _, v := range r.Votes {
		if v.Err == nil && !v.Cancelled && v.Verdict.Verdict != "" {
			ok++
		}
	}
	return ok >= quorum(len(r.Votes))
}

func quorum(n int) int {
	const independent = 2
	return min(n, independent)
}

func compareFindings(a, b Finding) int {
	return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), strings.Compare(a.What, b.What))
}

// grounded rejects findings that point at files or lines that do not exist, a common reviewer hallucination.
func grounded(repo string, f Finding) bool {
	if f.File == "" || filepath.IsAbs(f.File) || slices.Contains(strings.Split(filepath.ToSlash(f.File), "/"), "..") {
		return false
	}

	file, err := os.Open(filepath.Join(repo, f.File))
	if err != nil {
		return false
	}
	defer file.Close()

	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}

	if f.Line <= 0 {
		return true
	}

	lines := 0
	sc := bufio.NewScanner(file)
	const maxLineBytes = 1 << 20
	sc.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), maxLineBytes)
	for sc.Scan() {
		lines++
		if lines >= f.Line {
			return true
		}
	}
	return false
}
