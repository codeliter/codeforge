//nolint:err113 // dynamic error messages are okay in tests
//go:build eval

package review

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Recall on bugs nobody injected: changes from this repository's own history that a later "fix" commit repaired. The
// lines the fix rewrote, traced by git blame to the change that wrote them, are the labelled defects (see mineHistory).
// The reviewer sees the real change as it was committed, in a clone with no later history. A fix that rewrote a
// declaration is left out as a redesign (see redesigns): its lines were adapted, not wrong.
//
// The idea is the one in citation [14] of TECHNICAL.md, Stanley on Anthropic's code review: judge a review regime by
// what it lets through, not by how little attention it spends, since reviewing faster while more changes are reverted
// only moves the effort. Reverts and fixes are that outcome here.
//
//	CODEFORGE_EVAL_MODEL=provider/model go test -tags eval ./src/review -run TestEvalHistory -v -timeout 90m
//
// Optional: CODEFORGE_EVAL_HISTORY_SCAN (recent commits scanned for fixes, default 200), CODEFORGE_EVAL_HISTORY_CASES
// (most cases to run, default 8), CODEFORGE_EVAL_RUNS (default 3), CODEFORGE_EVAL_SETUPS, CODEFORGE_EVAL_DUMP, and the
// others of TestEvalLargeDiff.
// CODEFORGE_EVAL_LABEL_JUDGE (default: the eval model) reads each fix and keeps a label only when the fix repaired code
// that was wrong when it was written; CODEFORGE_EVAL_UNJUDGED=1 keeps every mined label. Without the judge the labels
// here are mostly changed requirements and wording, which no reviewer of the earlier change could have reported.
// It reports and never gates: a fix can rewrite a line for reasons that are not a bug, so a miss is evidence to read, not
// proof. "Other blockers" are unlabelled findings, many of them real.

const (
	historyMinBytes    = 3_000
	historyMaxBytes    = 150_000
	historyMaxDefects  = 6
	historyMaxFixLines = 40
)

func envInt(name string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return fallback
}

var fixedBy = regexp.MustCompile(`fixed by ([0-9a-f]{7})$`)

const judgeDiffBytes = 12_000

// judgeLabel asks a model whether the fix repaired a defect a reviewer of the earlier change could have reported. It
// returns the model's answer, which starts with YES for a label to keep. The judge sees the labelled lines as they
// were written, and the fix's message and its diff of that file.
func judgeLabel(ctx context.Context, bin, model, repo string, m minedCase, d Defect) (string, error) {
	fix := fixedBy.FindStringSubmatch(d.Name)
	if fix == nil {
		return "", fmt.Errorf("no fix named in %q", d.Name)
	}
	file, err := gitOut(ctx, repo, "show", m.Intro+":"+d.File)
	if err != nil {
		return "", err
	}
	lines := strings.Split(file, "\n")
	lo, hi := max(d.Lo-lineSlack-1, 0), min(d.Hi+lineSlack, len(lines))
	message, err := gitOut(ctx, repo, "log", "-1", "--format=%B", fix[1])
	if err != nil {
		return "", err
	}
	diff, err := gitOut(ctx, repo, "show", "--format=", fix[1], "--", d.File)
	if err != nil {
		return "", err
	}
	diff = diff[:min(len(diff), judgeDiffBytes)]
	prompt := fmt.Sprintf("A commit wrote lines %d-%d of %s, shown here with a few lines around them:\n\n%s\n\n"+
		"A later commit rewrote those lines. Its message:\n\n%s\nIts diff of that file:\n\n%s\n\n"+
		"Were lines %d-%d wrong when they were written: a defect that a careful reviewer of the first commit could have reported from the code alone? "+
		"Answer NO when the later commit changed wording, a message, a prompt, a requirement or the design, or added a feature the first commit did not need. "+
		"Use no tools. Answer with YES or NO as the first word, then one sentence.",
		d.Lo, d.Hi, d.File, strings.Join(lines[lo:hi], "\n"), message, diff, d.Lo, d.Hi)
	out, err := exec.CommandContext(ctx, bin, "--headless", "--no-profile", "--no-genome", "--model", model, prompt).Output()
	if err != nil {
		return "", fmt.Errorf("judging %s: %w", d.Name, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// judgeLabels keeps the labels the judge calls defects, and the cases that still have one. A label the judge does not
// answer for is dropped: an unjudged label is the noise this step removes.
func judgeLabels(t *testing.T, repo string, mined []minedCase) []minedCase {
	t.Helper()
	bin := cmpOr(os.Getenv("CODEFORGE_EVAL_BIN"), "empryo")
	model := cmpOr(os.Getenv("CODEFORGE_EVAL_LABEL_JUDGE"), os.Getenv("CODEFORGE_EVAL_MODEL"))
	var kept []minedCase
	for _, m := range mined {
		var defects []Defect
		for _, d := range m.Defects {
			answer, err := judgeLabel(t.Context(), bin, model, repo, m, d)
			yes := err == nil && strings.HasPrefix(strings.ToUpper(answer), "YES")
			if err != nil {
				answer = err.Error()
			}
			t.Logf("label %.7s %s: kept %v: %s", m.Intro, d.Name, yes, answer)
			if yes {
				defects = append(defects, d)
			}
		}
		if m.Defects = defects; len(defects) > 0 {
			kept = append(kept, m)
		}
	}
	return kept
}

func TestEvalHistory(t *testing.T) {
	if os.Getenv("CODEFORGE_EVAL_MODEL") == "" {
		t.Skip("set CODEFORGE_EVAL_MODEL=provider/model")
	}
	top, err := exec.CommandContext(t.Context(), "git", "rev-parse", "--show-toplevel").Output()
	require.NoError(t, err)
	mined, err := mineHistory(t.Context(), strings.TrimSpace(string(top)), mineOptions{
		Scan: envInt("CODEFORGE_EVAL_HISTORY_SCAN", 200), MinBytes: historyMinBytes, MaxBytes: historyMaxBytes, MaxDefects: historyMaxDefects, MaxFixLines: historyMaxFixLines,
	})
	require.NoError(t, err)
	if len(mined) == 0 {
		t.Skip("no fix commits with a reviewable change in the scanned history")
	}
	if os.Getenv("CODEFORGE_EVAL_UNJUDGED") == "" {
		if mined = judgeLabels(t, strings.TrimSpace(string(top)), mined); len(mined) == 0 {
			t.Skip("the judge found no fix that repaired a defect of an earlier change in the scanned history")
		}
	}
	mined = mined[:min(len(mined), envInt("CODEFORGE_EVAL_HISTORY_CASES", 8))]

	t.Setenv("CODEFORGE_EVAL_RUNS", strconv.Itoa(envInt("CODEFORGE_EVAL_RUNS", 3)))
	var cases []largeCase
	for _, m := range mined {
		t.Logf("%.7s (%d KB, %d bugs) later repaired by %.7s: %s", m.Intro, m.DiffBytes/bytesPerKB, len(m.Defects), m.Fix, m.Subject)
		cases = append(cases, largeCase{name: m.Intro[:7], base: m.Parent, head: m.Intro, defects: m.Defects})
	}
	evalCases(t, cases, false)
}
