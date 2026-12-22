package src

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/codeliter/codeforge/src/config"

	"github.com/codeliter/codeforge/assets"
	"github.com/codeliter/codeforge/src/guard"
	"github.com/codeliter/codeforge/src/review"

	"github.com/codeliter/codeforge/src/effort"
)

var (
	errGateFailed = errors.New("review gate failed")
	// errGateCapped is a gate that would not run: the branch has used its runs since its last pass.
	errGateCapped = errors.New("review gate not run: this branch has used its gate runs")
)

func stateDir(home string) string {
	return config.Dir(home)
}

// runGate reviews the current branch and uncommitted work and records a pass. It is voluntary: nothing,
// pushing and opening a PR included, waits for it.
func runGate(ctx context.Context, home, bin string, cfg config.Config, w io.Writer) error {
	// The gate is a review, so it has the same hard limit as codeforge review: one clock for collecting, classifying,
	// the reviewers and the tests. The reserve after the panel deadline is for the tree checks and recording the pass.
	end := time.Now().Add(review.HardLimit)
	ctx, cancel := context.WithDeadline(review.WithDeadline(ctx, end), end)
	defer cancel()

	wd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("finding working directory: %w", err)
	}
	repo, err := guard.RepoRoot(ctx, wd)
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}

	// The commit is read before the review and checked again after it, so a pass can never name a later HEAD.
	commit := cleanHead(ctx, repo)
	tree, err := guard.TreeID(ctx, repo)
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}

	local, err := review.LoadLocal(ctx, review.ExecRunner{})
	if err != nil {
		return fmt.Errorf("collecting changes: %w", err)
	}

	// A follow-up round after blocking findings sends the findings and only the files changed since, not the whole pack,
	// and keeps the tier the earlier round was judged at instead of paying the judges to size the same work again.
	usage := &gateUsage{}
	rounds := gateRounds(home)
	roundKey := review.RoundKey(repo, local.Branch, local.Base)
	prev, hadRound := rounds.Load(roundKey, time.Now())
	// The cap is the tool's, not only the skill's: after MaxGateRuns failed runs the gate shows what is left and stops,
	// so neither an agent nor a loop can keep paying for rounds of the same findings.
	if hadRound && prev.Capped() {
		printCapped(w, prev)
		return fmt.Errorf("%w: %d failed runs on this branch", errGateCapped, prev.FailedRuns())
	}
	accepts := gateAccepted(home)
	accepted := accepts.Load(roundKey, time.Now())
	digests := review.FileDigests(repo, local.Files)
	packed, note := local, review.AcceptedNote(accepted)
	var tier review.Tier
	var why string
	followUp := false
	if hadRound && len(prev.Blocking) > 0 && prev.Tree != tree {
		if changed := prev.ChangedSince(digests); len(changed) > 0 && len(changed) < len(local.Files) {
			packed.Files = changed
			packed.Diff = review.FilterDiff(local.Diff, changed)
			note = review.DeltaNote(prev, changed) + note
			followUp = true
			fmt.Fprintf(w, "codeforge gate: follow-up round, %d of %d files changed since the last review\n", len(changed), len(local.Files))
			if t, ok := review.Reuse(prev.Tier, local.Diff, local.Files); ok {
				tier, why = t, "tier kept from the previous round"
			}
		}
	}

	if hadRound {
		note = review.OpenNote(prev.Open) + note
	}

	// Cheap judges read the change and size the review; simple changes get one reviewer, risky ones the jury.
	if tier.Name == "" {
		classes := review.TierCache{Dir: filepath.Join(config.Dir(home), "review-cache")}
		classKey := review.CacheKey(tree, strings.Join(cfg.Judges, ","), assets.ReviewRubric)
		var seen bool
		if tier, why, seen = classes.Get(classKey, time.Now()); !seen {
			tier, why = review.Classify(ctx, judgesFor(bin, cfg.Judges, usage.add), local.Diff, local.Files)
			classes.Put(classKey, tier, why, time.Now())
		}
	}
	tier, why = review.RaiseForPaths(tier, why, local.Files, config.RiskyPaths(cfg))
	if why != "" {
		fmt.Fprintf(w, "codeforge gate: %s tier: %s\n", tier.Name, why)
	}
	if advice := review.SizeNote(len(local.Diff)); advice != "" {
		fmt.Fprintln(w, advice)
	}
	timed := tier.Timed()
	models := slices.Concat([]string{reviewerFor(tier, cfg.Review)}, review.JuryFor(tier, cfg.Review.SecondOpinion))
	// Every answer is recorded, so the run can be read or replayed later: see codeforge gate --replay.
	recorder := &review.Recorder{}
	reviewers := make([]review.Reviewer, len(models))
	for i, m := range models {
		t := timed
		if i > 0 {
			t = timed.Juror()
		}
		reviewers[i] = recorder.Wrap(review.EmpryoReviewer{Bin: bin, Model: m, Dir: repo, Tier: t, Wrap: sandboxCommand, Sink: usage.add})
	}

	brief := review.PromptLocal(local, tier, nil) + note + review.Pack(ctx, review.ExecRunner{}, repo, packed, tier)
	// A cached verdict stands only for the same inputs: the brief the reviewer read, the limits it ran under and the
	// engine that ran it. The model is keyed by the name asked for; Empryo does not yet report the snapshot it resolved.
	rubric := review.CacheKey(assets.Gate, review.VerdictInstructions, review.DoubtRule, tier.Name, strconv.FormatBool(followUp),
		review.CacheKey(brief), fmt.Sprintf("%+v %+v", timed, timed.Juror()), empryoVersion(ctx, bin))
	// The model that really answered last time is part of a verdict's key, so a name the provider moved to a newer
	// snapshot stops matching verdicts of the old one.
	resolutions := review.Resolutions{Dir: filepath.Join(config.Dir(home), "review-cache")}
	resolved := resolutions.Load(time.Now())
	opts := review.JuryOptions{
		Cache:    &review.Cache{Dir: filepath.Join(config.Dir(home), "review-cache")},
		CacheKey: func(model string) string { return review.CacheKey(tree, model, resolved[model], rubric) },
		// Every reviewer finishes: cancelling the others at the first blocker is why findings arrived one round at a time.
		StopEarly: false,
		Now:       time.Now(),
		OnHit:     recorder.Hit,
	}
	var followed *review.Round
	if hadRound && len(prev.Blocking) > 0 {
		followed, opts.Late = &prev, review.LateSince(prev, repo, local.Files)
	}
	opts.Cache.Prune(opts.Now)

	start := time.Now()
	fmt.Fprintf(w, "codeforge gate: %s tier (%s effort), %d reviewers on %s vs %s: %s\n",
		tier.Name, tier.Effort, len(reviewers), orBranch(local.Branch), local.Base, strings.Join(models, ", "))

	// The tests need no verdict from anyone, so they run while the reviewers work instead of after them. The reviewers
	// are read-only and the tree is re-checked after the review, so nothing they do can change what the tests see.
	panelCtx, stopPanel := context.WithDeadline(ctx, review.AgentEnd(ctx))
	defer stopPanel()
	// The tests get the whole review's time, not the panel's: a cold build that outlives the reviewers is slow, not
	// broken, and cutting it at the panel deadline reported a failing test where none failed.
	verifyCtx, stopVerify := context.WithDeadline(ctx, review.WorkDeadline(ctx))
	defer stopVerify()
	type verification struct {
		findings []review.Finding
		err      error
	}
	verified := make(chan verification, 1)
	go func() {
		fs, err := review.Verify(verifyCtx, review.ExecRunner{}, repo, local.Files)
		verified <- verification{fs, err}
	}()

	res, err := gatePanel(ctx, panelCtx, w, repo, local.Base, local.Diff, brief, reviewers, opts)
	// Findings the user accepted as they are stay off the blocking list; the tests' findings are added after, so a
	// failing test is never set aside.
	var setAside []review.Finding
	if err == nil {
		var moved bool
		res.Blocking, setAside, moved = review.SetAside(res.Blocking, accepted)
		if moved {
			if serr := accepts.Save(roundKey, accepted, time.Now()); serr != nil {
				fmt.Fprintln(w, "codeforge gate: could not save the accepted findings:", serr)
			}
		}
	}
	// Deterministic backstop, collected on every review rather than only on a pass: the code's own tests are evidence the
	// repository gives, and a reviewer that missed a failing test is wrong however it voted. They cover every changed
	// package even in a follow-up round, because a fix can break a package whose files did not change since the last
	// round. A jury error leaves nothing to add them to, so it stops the tests instead of waiting for them.
	var testsErr error
	if err != nil {
		stopVerify()
		<-verified
	} else if v := <-verified; v.err != nil {
		testsErr = v.err
		fmt.Fprintf(w, "codeforge gate: %v, so nothing about them is known and the review cannot pass\n", v.err)
	} else if len(v.findings) > 0 {
		res.Blocking = append(res.Blocking, v.findings...)
		fmt.Fprintf(w, "codeforge gate: the changed packages' tests fail, so the review cannot pass\n")
	}
	report(ctx, w, repo, res)
	reportAccepted(w, setAside)
	fmt.Fprintf(w, "codeforge gate: done in %s; %s\n", time.Since(start).Round(time.Second), usage.totals())
	saveGateRecord(home, w, review.GateRecord{At: start, Repo: repo, Tree: tree, Base: local.Base, Tier: tier.Name, Models: models,
		Engine: empryoVersion(ctx, bin), Brief: brief, Diff: local.Diff, Files: local.Files, Calls: recorder.Calls(), Hits: recorder.Hits(),
		Passed: err == nil && res.Passed(), Blocked: res.Blocking, Resolved: usage.resolved(), Prev: followed})
	// Verdicts are saved below under what answered now, which is what the next run's key will hold.
	maps.Copy(resolved, usage.resolved())
	resolutions.Save(resolved, time.Now())
	// Tests that did not finish leave the run without a verdict, whatever the reviewers said.
	if cerr := showGateResult(repo, err == nil && res.Passed(), len(res.Blocking), cmp.Or(err, testsErr), time.Now()); cerr != nil {
		fmt.Fprintln(w, "codeforge gate: could not show the result in Empryo:", cerr)
	}
	usage.record(gateRecord{At: time.Now(), Tier: tier.Name, Models: models, Files: len(packed.Files), Brief: len(brief),
		Elapsed: time.Since(start).Seconds(), Passed: err == nil && res.Passed(), Blocking: len(res.Blocking), FollowUp: followUp})
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}

	// Verdicts are cached for either outcome, but only if the tree they describe is still the one on disk.
	if after, err := guard.TreeID(ctx, repo); err == nil && after == tree {
		review.SaveVerdicts(res, opts)
		// The tests failed, so no verdict is cached: every rerun must re-verify instead of replaying a pass the repository
		// has already contradicted.
		if res.WithTests() {
			for _, m := range models {
				opts.Cache.Delete(opts.CacheKey(m))
			}
			for _, v := range res.Settled {
				opts.Cache.Delete(opts.CacheKey(v.Reviewer))
			}
		}
	}
	// Unfinished tests are no verdict on the code: no round is counted against the branch and no pass is recorded. The
	// reviewers' verdicts are cached above, so the next run only waits for the tests.
	if res.Passed() && testsErr != nil {
		return fmt.Errorf("gate: %w; run `codeforge gate` again, the reviewers' verdicts are kept", testsErr)
	}
	runs := 1
	if hadRound {
		runs = prev.FailedRuns() + 1
	}
	if after, err := guard.TreeID(ctx, repo); err == nil && after == tree {
		if res.Passed() {
			rounds.Clear(roundKey)
		} else if err := rounds.Save(roundKey, review.Round{Tree: tree, Tier: tier.Name, Files: digests, Blocking: res.Blocking, At: time.Now(), Runs: runs, Lines: review.FileLines(repo, local.Files),
			Open: review.CarryOpen(prev.Open, res)}); err != nil {
			fmt.Fprintln(w, "codeforge gate: could not save the review round:", err)
		}
	}
	if !res.Passed() {
		if runs >= review.MaxGateRuns {
			return fmt.Errorf("%w: %d blocking finding(s) after %d runs; stop and show them to the user. %s", errGateFailed, len(res.Blocking), runs, gateCapAdvice)
		}
		return fmt.Errorf("%w: %d blocking finding(s); check each against the code, fix the real ones together and run `codeforge gate` again (run %d of %d)", errGateFailed, len(res.Blocking), runs, review.MaxGateRuns)
	}

	// The pass, and any cached verdict, only counts if nothing changed while the reviewers worked.

	unlock, err := guard.LockContext(ctx, stateDir(home))
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	defer unlock()

	// Checked under the state lock, so nothing can change between this check and recording the pass.
	after, err := guard.TreeID(ctx, repo)
	if err != nil || after != tree || cleanHead(ctx, repo) != commit {
		return fmt.Errorf("%w: files or HEAD changed during the review; run `codeforge gate` again", errGateFailed)
	}

	st, err := guard.Load(stateDir(home))
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	// A pass is never recorded after the review's deadline or a cancel, however it was reached.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("gate: not recording a pass: %w", err)
	}
	st.PassGate(repo, tree, commit, fmt.Sprintf("%d reviewers passed", len(reviewers)), time.Now())
	if err := st.Save(stateDir(home)); err != nil {
		return fmt.Errorf("gate: %w", err)
	}

	// A follow-up round only reviewed the files that changed since the last blocking review, so say so: the pass covers
	// the tree, but nobody should read it as someone having read the whole change.
	coverage := ""
	if followUp {
		coverage = fmt.Sprintf(" after a follow-up check of %d changed file(s)", len(packed.Files))
	}

	if commit == "" {
		fmt.Fprintf(w, "codeforge gate: PASS%s for your uncommitted changes.\n", coverage)
		return nil
	}
	fmt.Fprintf(w, "codeforge gate: PASS%s for commit %.8s.\n", coverage, commit)
	return nil
}

// gatePanel is the part of a gate run that models answer: the jury, then settling the findings one reviewer raised,
// then proving leads and doubted findings with tests. A replay runs it again on the recorded answers.
func gatePanel(ctx, panelCtx context.Context, w io.Writer, repo, base, diff, brief string, reviewers []review.Reviewer, opts review.JuryOptions) (review.JuryResult, error) {
	res, err := review.Jury(panelCtx, repo, brief, reviewers, opts)
	if err != nil {
		return res, err //nolint:wrapcheck // the caller wraps it as the gate's error
	}
	res.Suspects = review.Suspects(res.Should, diff)
	// Findings only one reviewer raised are settled with a second run and a check by the other family, on a fresh
	// agent clock that still ends before the review's work deadline.
	settleCtx, stopSettle := context.WithDeadline(ctx, review.AgentEnd(ctx))
	var s review.Settlement
	res, s = review.Settle(settleCtx, repo, brief, reviewers, res, opts)
	stopSettle()
	// Settling may doubt every finding of a jury where one reviewer gave no verdict; one verdict cannot pass the gate.
	if res.Passed() && !res.Quorate() {
		err = fmt.Errorf("%w after settling its findings", review.ErrNoQuorum)
	}
	if s.Ran {
		fmt.Fprintf(w, "codeforge gate: %d blocking findings came from one reviewer only; a second run and a check by another model kept %d, doubted %d and found %d new leads\n",
			s.Lone, s.Confirmed, s.Doubted, s.Added)
	}
	if s.Late > 0 {
		fmt.Fprintf(w, "codeforge gate: %d late finding(s) on code the last round already reviewed did not repeat, so they are leads and do not block\n", s.Late)
	}
	// Leads and doubted findings get a failing test asked for; one that fails on the change and not on its base
	// blocks. The tests run in a sandbox with no network that cannot write to the repository.
	proveCtx, stopProve := context.WithDeadline(ctx, review.WorkDeadline(ctx))
	var pr review.Proof
	res, pr = review.Prove(proveCtx, repo, base, brief, reviewers[0], review.SandboxedGo(ctx), res, opts)
	stopProve()
	// So may a proof that refutes the last blocker of one verdict.
	if err == nil && res.Passed() && !res.Quorate() {
		err = fmt.Errorf("%w after proving its findings", review.ErrNoQuorum)
	}
	if pr.Ran {
		fmt.Fprintf(w, "codeforge gate: asked for tests for %d unconfirmed findings; %d compiled, %d proved a bug the change brings and %d show one in new code\n",
			pr.Tried, pr.Written, pr.Proven, pr.Shown)
	}
	if pr.Refuted > 0 {
		fmt.Fprintf(w, "codeforge gate: %d blocking finding(s) only one run raised no longer block: a test of each passes on the change\n", pr.Refuted)
	}
	if pr.Broken != "" {
		fmt.Fprintf(w, "codeforge gate: no proof test could run, so tests decided nothing: %s\n", pr.Broken)
	}
	return res, err
}

// reviewerFor picks the reviewer for a tier: the light model for docs when one is set, else the normal reviewer.
// The jury for bigger tiers always keeps the normal reviewer first.
func reviewerFor(t review.Tier, rc config.ReviewConfig) string {
	if t.Light && rc.Light != "" {
		return rc.Light
	}
	return rc.Model
}

func report(ctx context.Context, w io.Writer, repo string, res review.JuryResult) {
	for _, v := range res.Votes {
		switch {
		case v.Cancelled:
			fmt.Fprintf(w, "- %s: stopped early, another reviewer already blocked\n", v.Reviewer)
		case v.Err != nil:
			fmt.Fprintf(w, "- %s: no verdict (%v)\n", v.Reviewer, v.Err)
		case v.Cached:
			fmt.Fprintf(w, "- %s: %s (cached, same changes). %s\n", v.Reviewer, v.Verdict.Verdict, v.Verdict.Summary)
		default:
			fmt.Fprintf(w, "- %s: %s. %s\n", v.Reviewer, v.Verdict.Verdict, v.Verdict.Summary)
		}
	}

	reportFindings(w, repo, res, codeStyleFor(ctx, w))
}

// reportFindings prints the findings grouped by file, each with the lines of code around it, so the review reads next
// to the code.
func reportFindings(w io.Writer, repo string, res review.JuryResult, st codeStyle) {
	section := func(title string, fs []review.Finding, withCode bool) {
		if len(fs) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s\n", st.paint(st.pal.bold, title+":"))
		sorted := slices.Clone(fs)
		slices.SortStableFunc(sorted, func(a, b review.Finding) int { return strings.Compare(a.File, b.File) })
		width := 0
		if st.wrap {
			width = st.width
		}
		for i, f := range sorted {
			// One blank line before each file heading, and between findings of one file when they show code.
			if i == 0 || sorted[i-1].File != f.File {
				fmt.Fprintf(w, "\n%s\n", st.paint(st.pal.accent, f.File))
			} else if withCode {
				fmt.Fprintln(w)
			}
			spans := []span{{text: f.File + ":" + strconv.Itoa(f.Line), code: st.pal.accent}, {text: f.What}}
			if f.Invariant != "" {
				spans = append(spans, span{text: "(breaks: " + f.Invariant + ")", code: st.pal.dim})
			}
			fmt.Fprint(w, wrapFinding(st, width, spans...))
			if withCode {
				fmt.Fprint(w, codeAround(repo, f.File, f.Line, st))
			}
		}
	}
	section("Blocking", res.Blocking, true)
	section("Should", res.Should, true)
	section("Doubted (one reviewer raised it, a second run did not, and another model's check or a passing test speaks against it)", res.Doubted, true)
	section("Leads (only one run found these; they do not block)", res.Leads, true)
	section("Dropped (file or line does not exist)", res.Unverified, false)
}

// cleanHead is the HEAD commit when the tree has no uncommitted or untracked changes, otherwise "".
func cleanHead(ctx context.Context, repo string) string {
	statusCmd := exec.CommandContext(ctx, "git", "-C", repo, "status", "--porcelain", "--", ".", ":(exclude).empryo")
	effort.Bound(statusCmd)
	status, err := statusCmd.Output()
	effort.Reap(statusCmd)
	if err != nil || len(status) > 0 {
		return ""
	}
	headCmd := exec.CommandContext(ctx, "git", "-C", repo, "rev-parse", "HEAD")
	effort.Bound(headCmd)
	head, err := headCmd.Output()
	effort.Reap(headCmd)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(head))
}

func orBranch(b string) string {
	if b == "" {
		return "(detached)"
	}
	return b
}
