//nolint:err113 // dynamic error messages are okay in tests
//go:build eval

package review

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Large-diff recall: the case the tiny repositories cannot test. Each case is a real multi-file diff from this
// repository's history with known bugs injected into it, so the step and time caps are under real pressure. Cases
// differ in size and in the kind of bug (flipped conditions, boundaries, inverted comparators, swapped operators).
//
//	CODEFORGE_EVAL_MODEL=provider/model go test -tags eval ./src/review -run TestEvalLargeDiff -v -timeout 90m
//
// Optional: CODEFORGE_EVAL_CASES (comma list of case names), CODEFORGE_EVAL_SETUPS (comma list of setup names),
// CODEFORGE_EVAL_DUMP=1 (log every blocking finding), CODEFORGE_EVAL_JURORS, CODEFORGE_EVAL_BIN, CODEFORGE_EVAL_RUNS
// (default 6 runs per setup and case, run in parallel).
// Scoring is a heuristic (ScoreBlocking credits each finding to the one defect it fits best), so recall is comparable
// between setups, not an absolute figure. Spurious blockers are not all false positives here: the real diffs have defects of their own that nobody labelled, so
// spurious is reported, never gated. Gated when both setups ran: across all cases, parallel returns a verdict in at
// least minVerdictRate of the runs and its recall stays at recallFloor of the lone reviewer's.

const minVerdictRate = 0.95

type mutation struct {
	file, from, to string
	defect         Defect
}

type largeCase struct {
	name       string
	base, head string
	mutations  []mutation
	// defects are bugs already in the change, found by mining history; mutations are the ones injected into it.
	defects []Defect
}

func mut(file string, line int, from, to, name string, keywords ...string) mutation {
	return mutation{file, from, to, Defect{Name: name, File: file, Lo: line, Hi: line, Keywords: keywords}}
}

var largeCases = []largeCase{
	{"gate-clock", "v0.10.3~8", "v0.10.3", []mutation{
		mut("src/review/clock.go", 64, "return minTime(time.Now().Add(AgentLimit), WorkDeadline(ctx))", "return minTime(time.Now().Add(AgentLimit), Deadline(ctx))", "agent end ignores the reserve", "reserve", "WorkDeadline"),
		mut("src/review/recall.go", 25, "f.Line >= d.Lo-lineSlack && f.Line <= d.Hi+lineSlack", "f.Line >= d.Lo-lineSlack || f.Line <= d.Hi+lineSlack", "line match always true", "always", "||", "any line"),
		mut("src/gate.go", 178, "after != tree || cleanHead(ctx, repo) != commit", "after != tree && cleanHead(ctx, repo) != commit", "pass recorded after HEAD moved", "&&", "HEAD", "commit changed"),
		mut("src/guard/lock.go", 55, "if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {", "if !errors.Is(err, syscall.EWOULDBLOCK) || !errors.Is(err, syscall.EINTR) {", "held lock fails instead of waiting", "EWOULDBLOCK", "||", "never waits", "held"),
		mut("src/review/panel.go", 50, "if v.Err != nil || v.Verdict.Verdict == \"\" {", "if v.Err != nil && v.Verdict.Verdict == \"\" {", "failed juror counted as a verdict", "&&", "v.Err", "error vote"),
		mut("src/reviewcmd.go", 147, "left := min(review.AgentLimit, time.Until(review.WorkDeadline(ctx))) - review.KillGrace", "left := max(review.AgentLimit, time.Until(review.WorkDeadline(ctx))) - review.KillGrace", "reviewer time exceeds the deadline", "max(", "exceed", "longer than"),
	}, nil},
	{"provider-chains", "f726928~1", "80631c1", []mutation{
		mut("src/model_levels.go", 59, "if i < len(a) {", "if i <= len(a) {", "version compare reads past the end", "len(a)", "out of range", "panic", "<="),
		mut("src/model_levels.go", 98, "if (da <= 0) != (db <= 0) {", "if (da < 0) != (db <= 0) {", "equal version sorted as newer", "da < 0", "equal", "inconsistent"),
		mut("src/model_levels.go", 114, "if (sa.vendor == target.vendor) != (sb.vendor == target.vendor) {", "if (sa.vendor == target.vendor) == (sb.vendor == target.vendor) {", "vendor preference inverted", "==", "inverted", "same vendor", "comparator"),
		mut("src/model_levels.go", 120, "if c := compareVersions(sb.version, sa.version); c != 0 {", "if c := compareVersions(sa.version, sb.version); c != 0 {", "oldest stand-in chosen first", "newest", "order", "reversed", "swapped"),
		mut("src/models_delta.go", 23, "return providerID(a.Primary) == providerID(b.Primary) && slices.Equal(a.Backups(), b.Backups())", "return providerID(a.Primary) == providerID(b.Primary) || slices.Equal(a.Backups(), b.Backups())", "policy change goes unnoticed", "||", "same primary", "backups", "unnoticed"),
		mut("src/guard/rules.go", 266, "return len(args) == 0 || len(args) == 1 && (args[0] == \"show\" || args[0] == \"list\")", "return len(args) == 0 || len(args) >= 1 && (args[0] == \"show\" || args[0] == \"list\")", "read-only provider listing accepts extra arguments", ">= 1", "extra arguments", "read-only", "len(args)"),
	}, nil},
	{"learn-habits", "540dd93~1", "c58165d", []mutation{
		mut("src/learn_habits.go", 248, "hasExit && (exit == 0) != ok {", "hasExit && (exit == 0) == ok {", "agreeing signals marked incomplete", "== ok", "disagree", "inverted", "incomplete"),
		mut("src/learn_habits.go", 358, "o.RevertedAt != nil || o.Status == store.StatusIncomplete {", "o.RevertedAt == nil || o.Status == store.StatusIncomplete {", "only reverted outcomes count", "RevertedAt", "reverted", "== nil", "skips"),
		mut("src/learn_habits.go", 135, "\"..\") || filepath.IsAbs(p) {", "\"..\") && filepath.IsAbs(p) {", "parent path or absolute path allowed", "&&", "..", "absolute", "traversal"),
		mut("src/learn_habits.go", 382, "h.Passed >= minHabitPasses", "h.Passed > minHabitPasses", "habit needs one pass more than the minimum", "minHabitPasses", "one more pass", "minimum"),
		mut("src/learn_habits.go", 388, "out = out[:maxHabits]", "out = out[:maxHabits-1]", "one habit too few kept", "maxHabits", "one fewer", "-1", "cap"),
	}, nil},
	{"commit-gate", "c034439~1", "c034439", []mutation{
		mut("src/guard/commitgate.go", 72, "if endpoint && (slices.ContainsFunc(w, isBodyFlag) || sendsWrite(w)) {", "if endpoint || (slices.ContainsFunc(w, isBodyFlag) || sendsWrite(w)) {", "every gh api read counts as a post", "endpoint", "||", "read", "every call"),
		mut("src/guard/commitgate.go", 100, "case (a == \"-X\" || a == \"--method\") && i+1 < len(w):", "case (a == \"-X\" || a == \"--method\") && i+1 <= len(w):", "method flag reads past the end", "i+1", "<=", "out of range", "panic"),
		mut("src/guard/commitgate.go", 107, "if m != \"\" && !strings.EqualFold(m, \"GET\") {", "if m != \"\" && strings.EqualFold(m, \"GET\") {", "GET counted as a write", "GET", "EqualFold", "inverted", "write"),
		mut("src/guard/commitgate.go", 138, "if w := commandWords(seg); len(w) > 0 && editsByCommand(w) {", "if w := commandWords(seg); len(w) > 1 && editsByCommand(w) {", "a one-word edit command is missed", "len(w) > 1", "one word", "single", "missed"),
		mut("src/hookcmd.go", 47, "if !edit || headless {", "if !edit && headless {", "headless edits are gated and reads are not let through", "headless", "&&", "!edit"),
	}, nil},
	{"ticket-plan", "466a357~1", "466a357", []mutation{
		mut("src/guard/commitgate.go", 126, "return len(answers) > 0 && answers[len(answers)-1] == AnswerPost", "return len(answers) > 0 && answers[0] == AnswerPost", "first answer read instead of the last", "answers[0]", "last answer", "first answer", "latest"),
		mut("src/guard/commitgate.go", 191, "if !skipped && in.Tool == current[0].Tool && sameJSON(in.Args, current[0].Args) {", "if !skipped && in.Tool == current[0].Tool || sameJSON(in.Args, current[0].Args) {", "a call matches on its arguments alone", "||", "sameJSON", "precedence", "other tool"),
		mut("src/guard/commitgate.go", 204, "return string(a) == string(b)", "return string(a) != string(b)", "unparsable arguments compare inverted", "!=", "invalid json", "inverted", "string(a)"),
		mut("src/hookcmd.go", 40, "if handOffs > 1 {", "if handOffs > 2 {", "two expert hand-offs in one call allowed", "handOffs", "> 2", "two", "more than one"),
		mut("src/hookcmd.go", 43, "if expert && (!ok || !facts.ExpertGranted) {", "if expert && (!ok && !facts.ExpertGranted) {", "an ungranted hand-off goes through", "ExpertGranted", "&&", "granted", "!ok"),
	}, nil},
	{"ci-coverage", "edd3fc1~1", "edd3fc1", []mutation{
		mut("src/review/coverage.go", 49, "if !coverageCheck.MatchString(c.Name) || hasCoverage(out, c.Name) {", "if coverageCheck.MatchString(c.Name) || hasCoverage(out, c.Name) {", "coverage checks skipped and others kept", "MatchString", "inverted", "coverage check", "c.Name"),
		mut("src/review/coverage.go", 67, "if seen[s.Context] || !coverageCheck.MatchString(s.Context) {", "if seen[s.Context] && !coverageCheck.MatchString(s.Context) {", "duplicate and unrelated statuses kept", "seen", "&&", "duplicate", "s.Context"),
		mut("src/review/coverage.go", 73, "if strings.TrimSpace(s.Description) != \"\" && !hasCoverage(out, s.Context) {", "if strings.TrimSpace(s.Description) == \"\" && !hasCoverage(out, s.Context) {", "only empty statuses kept", "Description", "empty", "== \"\"", "inverted"),
		mut("src/review/coverage.go", 79, "return out[:min(len(out), maxCoverageChecks)]", "return out[:max(len(out), maxCoverageChecks)]", "slicing past the end panics", "max(", "out of range", "panic", "maxCoverageChecks"),
		mut("src/run.go", 95, "return a != \"--yes\" && a != \"-y\" })", "return a != \"--yes\" || a != \"-y\" })", "setup rejects --yes", "||", "--yes", "always true", "-y"),
	}, nil},
	{"ide-diff", "8cc26c2~1", "8cc26c2", []mutation{
		mut("src/ideopen.go", 516, "if _, err := git(\"rev-parse\", \"--absolute-git-dir\"); err != nil {", "if _, err := git(\"rev-parse\", \"--absolute-git-dir\"); err == nil {", "every repository refused as not one", "err == nil", "errNotRepo", "inverted", "absolute-git-dir"),
		mut("src/ideopen.go", 529, "for i := 0; i+1 < len(fields); i += 2 {", "for i := 0; i < len(fields); i += 2 {", "an odd field list reads past the end", "i+1", "out of range", "panic", "odd"),
		mut("src/ideopen.go", 530, "Deleted: fields[i] == \"D\"}", "Deleted: fields[i] == \"A\"}", "added files marked deleted", "\"A\"", "deleted", "status", "added"),
		mut("src/ideopen.go", 624, "if use.Kind == ideGoto && tabs < maxDiffTabs {", "if use.Kind == ideGoto && tabs <= maxDiffTabs {", "one diff tab more than the cap", "maxDiffTabs", "<=", "one more", "cap"),
		mut("src/ideopen.go", 647, "case tabs == len(files):", "case tabs == len(files)-1:", "all opened reported with one missing", "len(files)-1", "one missing", "all", "-1"),
	}, nil},
	{"protect-sessions", "1b909dc~1", "1b909dc", []mutation{
		mut("src/guard/protect.go", 166, "case hit == \"\" && (protectedPath(p, in.Cwd, home) || protectedAncestor(p, in.Cwd, home)):", "case hit == \"\" && (protectedPath(p, in.Cwd, home) && protectedAncestor(p, in.Cwd, home)):", "a protected path alone is not caught", "protectedAncestor", "&&", "protectedPath", "both"),
		mut("src/guard/protect.go", 178, "if hit == \"\" || onlyReads(in) {", "if hit == \"\" && onlyReads(in) {", "protected reads refused and unprotected writes too", "onlyReads", "&&", "hit", "reads"),
		mut("src/guard/protect.go", 205, "return len(CheckTool(bare, true).Blocked) == 0 && !scriptCall.MatchString(code) && !editWord.MatchString(code)", "return len(CheckTool(bare, true).Blocked) == 0 || !scriptCall.MatchString(code) && !editWord.MatchString(code)", "a script that edits counts as a read", "||", "editWord", "scriptCall", "precedence"),
		mut("src/guard/protect.go", 249, "if strings.Contains(text, \".empryo/sessions\") || strings.Contains(text, \"session.jsonl\") {", "if strings.Contains(text, \".empryo/sessions\") && strings.Contains(text, \"session.jsonl\") {", "one session marker alone is not caught", "&&", "session.jsonl", ".empryo/sessions", "both"),
		mut("src/guard/tool.go", 417, "if in.Tool == \"run_tool\" && slices.Contains(editTools, name) {", "if in.Tool != \"run_tool\" && slices.Contains(editTools, name) {", "edits through run_tool are missed", "!=", "run_tool", "inverted", "editTools"),
	}, nil},
	{"jira-ticket", "43ea462~1", "43ea462", []mutation{
		mut("src/jiraticket.go", 94, "if f.Priority.Name != \"\" {", "if f.Priority.Name == \"\" {", "priority shown only when it is empty", "Priority", "== \"\"", "empty", "inverted"),
		mut("src/jiraticket.go", 97, "if len(f.Labels) > 0 {", "if len(f.Labels) > 1 {", "a single label is dropped", "Labels", "> 1", "single label", "one label"),
		mut("src/jiraticket.go", 109, "if len(text) > maxTicketText {", "if len(text) < maxTicketText {", "short tickets are cut and panic", "maxTicketText", "<", "panic", "out of range"),
		mut("src/jiraticket.go", 119, "if json.Unmarshal(raw, &s) == nil {", "if json.Unmarshal(raw, &s) != nil {", "a plain-text description is lost", "Unmarshal", "!= nil", "inverted", "string description"),
		mut("src/startcmd.go", 33, "if w.description == \"\" && w.details == \"\" {", "if w.description == \"\" || w.details == \"\" {", "a ticket without a description is refused", "||", "details", "description", "either"),
	}, nil},
}

// buildLargeRepo makes the case's repository; it reports false when the case's commits are not in this clone, so one
// missing case skips only itself.
func buildLargeRepo(t *testing.T, c largeCase) (string, []Defect, bool) {
	t.Helper()
	top, err := exec.CommandContext(t.Context(), "git", "rev-parse", "--show-toplevel").Output()
	require.NoError(t, err)
	root := strings.TrimSpace(string(top))
	for _, ref := range []string{c.base, c.head} {
		if err := exec.CommandContext(t.Context(), "git", "-C", root, "rev-parse", "--verify", "-q", ref).Run(); err != nil {
			t.Logf("%s: %s is not in this clone, case skipped", c.name, ref)
			return "", nil, false
		}
	}
	dir := t.TempDir()
	out, err := exec.CommandContext(t.Context(), "git", "clone", "-q", "--no-checkout", root, dir).CombinedOutput()
	require.NoError(t, err, string(out))
	gitIn(t, dir, "remote", "remove", "origin")
	gitIn(t, dir, "checkout", "-q", "-B", "main", c.base)
	gitIn(t, dir, "checkout", "-q", "-B", "feature", c.head)
	if len(c.mutations) > 0 {
		// One commit holding the whole change plus the injected bugs, so the history shows no original to compare with.
		gitIn(t, dir, "reset", "-q", "--soft", "main")
	}
	var defects []Defect
	for _, m := range c.mutations {
		p := dir + "/" + m.file
		body, err := os.ReadFile(p)
		require.NoError(t, err)
		require.Equal(t, 1, strings.Count(string(body), m.from), "%s: the injected line must exist exactly once at %s", m.file, c.head)
		require.NoError(t, os.WriteFile(p, []byte(strings.Replace(string(body), m.from, m.to, 1)), 0o600))
		defects = append(defects, m.defect)
	}
	gitIn(t, dir, "add", "-A")
	if len(c.mutations) > 0 {
		gitIn(t, dir, "commit", "-q", "-m", "change")
	}
	isolateRepo(t, dir)
	return dir, append(defects, c.defects...), true
}

// isolateRepo removes everything a reviewer could use to look ahead: tags, the clone's remote, old reflog entries and
// the objects only they kept alive. A reviewer that can run git log must not be able to read the commit that fixes the
// bug it is looking for.
func isolateRepo(t *testing.T, dir string) {
	t.Helper()
	tags, err := exec.CommandContext(t.Context(), "git", "-C", dir, "tag", "-l").Output()
	require.NoError(t, err)
	if names := strings.Fields(string(tags)); len(names) > 0 {
		gitIn(t, dir, append([]string{"tag", "-d"}, names...)...)
	}
	gitIn(t, dir, "reflog", "expire", "--expire=now", "--all")
	gitIn(t, dir, "gc", "-q", "--prune=now")
}

// retrying repeats a run the engine failed outright when there is time left, like the gate's jury does; many reviewers
// in parallel make the engine fail fast now and then, and that is not the reviewer's recall.
type retrying struct{ Reviewer }

func (r retrying) Review(ctx context.Context, brief string) (string, error) {
	out, err := r.Reviewer.Review(ctx, brief)
	if err != nil && retryableRun(ctx, out, err) {
		return r.Reviewer.Review(ctx, brief)
	}
	return out, err
}

type lsetup struct {
	name    string
	tier    Tier
	timeout time.Duration
	run     func(ctx context.Context, brief string) (string, error)
}

type runResult struct {
	score    Score
	verdict  bool
	elapsed  time.Duration
	err      error
	blocking int
	tail     string
}

func TestEvalLargeDiff(t *testing.T) {
	cases := largeCases
	if only := os.Getenv("CODEFORGE_EVAL_CASES"); only != "" {
		cases = slices.DeleteFunc(slices.Clone(cases), func(c largeCase) bool { return !slices.Contains(strings.Split(only, ","), c.name) })
	}
	evalCases(t, cases, true)
}

// evalCases runs the lone reviewer and the reviewer with a jury on every case, and reports recall per case and in all.
// With gate set it also fails when the jury setup loses verdicts or recall to the lone reviewer.
func evalCases(t *testing.T, cases []largeCase, gate bool) {
	t.Helper()
	model := os.Getenv("CODEFORGE_EVAL_MODEL")
	if model == "" {
		t.Skip("set CODEFORGE_EVAL_MODEL=provider/model")
	}
	applyEvalKnobs(t)
	bin := cmpOr(os.Getenv("CODEFORGE_EVAL_BIN"), "empryo")
	runs := 6
	if v, err := strconv.Atoi(os.Getenv("CODEFORGE_EVAL_RUNS")); err == nil && v > 0 {
		runs = v
	}
	jurors := strings.Split(cmpOr(os.Getenv("CODEFORGE_EVAL_JURORS"), "litellm-llmgateway/llmgateway/gpt-6.1-sol"), ",")
	risky := TierRisky
	risky.Jury = false
	timedTier := risky.Timed()

	type total struct {
		found, chances, verdicts, runs, spurious int
		times                                    []time.Duration
		missed                                   map[string]int
	}
	totals := map[string]*total{}
	for _, c := range cases {
		dir, defects, ok := buildLargeRepo(t, c)
		if !ok {
			continue
		}
		l, err := LoadLocal(t.Context(), dirRunner{dir: dir})
		require.NoError(t, err)
		t.Logf("%s: %d files, %d bytes of diff, %d seeded defects", c.name, len(l.Files), len(l.Diff), len(defects))

		one := func(m string, tier Tier) Reviewer {
			return EmpryoReviewer{Bin: bin, Model: m, Dir: dir, Tier: tier}
		}
		// The main reviewer is retried here; the jurors are not, because Jury already retries them.
		main := func() Reviewer { return retrying{one(model, timedTier)} }
		// CODEFORGE_EVAL_LIMIT (a Go duration) gives every run a longer clock than codeforge review's, to tell a slow
		// reviewer from a weak one.
		limit := AgentLimit
		if d, err := time.ParseDuration(os.Getenv("CODEFORGE_EVAL_LIMIT")); err == nil && d > 0 {
			limit = d
		}
		setups := []lsetup{
			{"alone", timedTier, limit, func(ctx context.Context, brief string) (string, error) {
				return main().Review(ctx, brief)
			}},
			// What codeforge review does with a jury: the reviewer starts at once and never waits; the jurors run beside it
			// and their blocking findings are added unverified.
			{"parallel", timedTier, limit, func(ctx context.Context, brief string) (string, error) {
				rs := make([]Reviewer, len(jurors))
				for i, m := range jurors {
					rs[i] = one(m, timedTier)
				}
				var pipe Pipeline
				pipe.Start(ctx, dir, brief, rs, func() {})
				text, err := main().Review(ctx, brief)
				res, _ := pipe.Wait(ctx)
				v, perr := ParseVerdict(text)
				if perr != nil {
					return text, err
				}
				for _, vote := range res.Votes {
					v.Blocking = append(v.Blocking, vote.Verdict.Blocking...)
				}
				out, merr := json.Marshal(v)
				if merr != nil {
					return text, fmt.Errorf("encoding the merged verdict: %w", merr)
				}
				return string(out), err
			}},
		}
		if only := os.Getenv("CODEFORGE_EVAL_SETUPS"); only != "" {
			setups = slices.DeleteFunc(setups, func(s lsetup) bool { return !slices.Contains(strings.Split(only, ","), s.name) })
		}
		for _, s := range setups {
			out := make([]runResult, runs)
			var wg sync.WaitGroup
			for i := range runs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					brief := PromptLocal(l, s.tier, nil) + Pack(t.Context(), ExecRunner{}, dir, l, s.tier)
					ctx, cancel := context.WithTimeout(t.Context(), s.timeout)
					defer cancel()
					start := time.Now()
					text, rerr := s.run(ctx, brief)
					r := runResult{elapsed: time.Since(start), err: rerr, tail: tail(text)}
					if v, perr := ParseVerdict(text); perr == nil {
						r.verdict, r.blocking = true, len(v.Blocking)
						r.score = ScoreBlocking(defects, v.Blocking)
						if os.Getenv("CODEFORGE_EVAL_DUMP") != "" {
							for _, b := range v.Blocking {
								t.Logf("%s/%s finding %s:%d %s", c.name, s.name, b.File, b.Line, b.What)
							}
							// A defect named only as a should is a reviewer that saw the bug and did not block on it.
							for _, b := range v.Should {
								t.Logf("%s/%s should %s:%d %s", c.name, s.name, b.File, b.Line, b.What)
							}
						}
					} else if r.err == nil {
						r.err = perr
					}
					out[i] = r
				}()
			}
			wg.Wait()

			a := totals[s.name]
			if a == nil {
				a = &total{missed: map[string]int{}}
				totals[s.name] = a
			}
			var found int
			for i, r := range out {
				a.runs++
				a.chances += len(defects)
				a.times = append(a.times, r.elapsed)
				if !r.verdict {
					t.Logf("%s/%s run %d: no verdict after %s (%v) output ends: %q", c.name, s.name, i, r.elapsed.Round(time.Second), r.err, r.tail)
					for _, d := range defects {
						a.missed[c.name+": "+d.Name]++
					}
					continue
				}
				a.verdicts++
				found += len(r.score.Found)
				a.found += len(r.score.Found)
				a.spurious += r.score.Spurious
				for _, m := range r.score.Missed {
					a.missed[c.name+": "+m]++
				}
			}
			t.Logf("%s/%-8s recall %.2f (%d/%d)", c.name, s.name, float64(found)/float64(len(defects)*runs), found, len(defects)*runs)
		}
	}

	if len(totals) == 0 {
		t.Skip("none of the cases' commits are in this clone")
	}
	var report strings.Builder
	recall := map[string]float64{}
	for _, name := range []string{"alone", "parallel"} {
		a := totals[name]
		if a == nil {
			continue
		}
		slices.Sort(a.times)
		recall[name] = float64(a.found) / float64(a.chances)
		fmt.Fprintf(&report, "\n%-8s recall %.2f (%d/%d)  verdict rate %.2f (%d/%d)  other blockers %d  median %s  slowest %s",
			name, recall[name], a.found, a.chances, float64(a.verdicts)/float64(a.runs), a.verdicts, a.runs, a.spurious,
			a.times[len(a.times)/2].Round(time.Second), a.times[len(a.times)-1].Round(time.Second))
		keys := make([]string, 0, len(a.missed))
		for k := range a.missed {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&report, "\n          missed %dx: %s", a.missed[k], k)
		}
	}
	t.Log(report.String())

	// The gate applies when both setups ran: parallel is what codeforge review does, alone is the baseline it must not lose to.
	treated, base := totals["parallel"], totals["alone"]
	if !gate {
		return
	}
	if treated == nil || base == nil {
		t.Log("a filtered run compares nothing: run both setups to apply the gate")
		return
	}
	require.GreaterOrEqual(t, float64(treated.verdicts)/float64(treated.runs), minVerdictRate, "reviews must return a verdict")
	require.Positive(t, recall["alone"], "the baseline found nothing, so recall cannot be compared")
	require.GreaterOrEqual(t, recall["parallel"], recall["alone"]*recallFloor, "recall must stay within %.0f%% of the baseline", recallFloor*100)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
