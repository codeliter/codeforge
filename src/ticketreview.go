package src

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/guard"
	"github.com/codeliter/codeforge/src/review"
)

const (
	// maxGateRounds bounds how often codeforge sends blocking findings back to the agent before handing over: the
	// gate's own cap, so the loop never ends on a run the gate refuses.
	maxGateRounds = review.MaxGateRuns
	gateFixPrompt = "codeforge gate reported blocking issues in your change. Check each Blocking finding below against the code before changing anything: " +
		"the reviewer can be wrong. Fix every real one in one batch, and treat one you cannot settle as real. Fix the Leads that are real in the same batch; they do not block, but one left in often blocks the next round. When a Blocking finding is wrong, leave that code as it is " +
		"and give the finding's path:line and your evidence in your final answer; the user decides on it. Then re-run the build, lint and tests of what you changed, " +
		"and stop. Do not open the PR.\n\n<gate>\n%s\n</gate>"
)

// gateRunner reviews the working tree and returns the report and whether it passed.
type gateRunner func(ctx context.Context) (report string, passed bool, err error)

// engineTurn runs one more headless turn in the saved session with this prompt.
type engineTurn func(ctx context.Context, prompt string) error

// ticketReviewLoop runs the review gate after the ticket's implementation turn, and gives blocking findings back to
// the agent until the gate passes or the rounds run out. It never blocks the TUI from opening: a failing or broken
// gate is reported, and the user continues from there. tree identifies the working tree: when a turn leaves it as it was,
// the agent judged every finding wrong, and another review of the same code would only spend a run.
func ticketReviewLoop(ctx context.Context, gate gateRunner, fix engineTurn, tree func(context.Context) string, w io.Writer) {
	for round := 1; round <= maxGateRounds; round++ {
		fmt.Fprintf(w, "codeforge: reviewing the change (round %d of %d)...\n", round, maxGateRounds)
		report, passed, err := gate(ctx)
		fmt.Fprint(w, report)
		switch {
		case errors.Is(err, errGateCapped):
			fmt.Fprintln(w, "codeforge: the gate's runs on this branch are used up; the findings are above. Continue in the session.")
			return
		case err != nil:
			// The reviewers could not give a verdict (unreachable, timed out, no diff): nothing to send back.
			fmt.Fprintln(w, "codeforge: review could not run:", err)
			fmt.Fprintln(w, "codeforge: run `codeforge gate` in the session once the reviewers are reachable.")
			return
		case passed:
			fmt.Fprintln(w, "codeforge: review passed.")
			return
		case round == maxGateRounds:
			fmt.Fprintf(w, "codeforge: review still blocking after %d rounds; the findings are above. Continue in the session.\n", maxGateRounds)
			return
		}
		fmt.Fprintln(w, "codeforge: sending the blocking findings back to the agent...")
		before := tree(ctx)
		if err := fix(ctx, fmt.Sprintf(gateFixPrompt, strings.TrimSpace(report))); err != nil {
			fmt.Fprintln(w, "codeforge: fixing the findings failed:", err)
			return
		}
		if before != "" && tree(ctx) == before {
			fmt.Fprintln(w, "codeforge: the agent changed nothing, so the gate is not run again. Its reasons are in the session; accept a finding there (`codeforge gate accept PATH:LINE REASON`) or have it fixed.")
			return
		}
	}
}

// codeforgeGate adapts runGate: the report text and whether the gate passed.
func codeforgeGate(home, bin string, cfg config.Config) gateRunner {
	return func(ctx context.Context) (string, bool, error) {
		var out strings.Builder
		err := runGate(ctx, home, bin, cfg, &out)
		if errors.Is(err, errGateFailed) {
			return out.String(), false, nil
		}
		return out.String(), err == nil, err
	}
}

// sessionTurn runs one headless turn in the saved session, the same way the first ticket turn ran.
func sessionTurn(home, bin, id string) engineTurn {
	return func(ctx context.Context, prompt string) error {
		if id == "" {
			return errSessionMissing
		}
		argv, env, err := launchCommand(ctx, home, bin, modeTicket, []string{"--session", id, "--headless", prompt})
		if err != nil {
			return err
		}
		return runInteractive(ctx, argv, env)
	}
}

// workingTree identifies the working tree the session works in, or "" when it cannot be read.
func workingTree(ctx context.Context) string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	repo, err := guard.RepoRoot(ctx, wd)
	if err != nil {
		return ""
	}
	id, err := guard.TreeID(ctx, repo)
	if err != nil {
		return ""
	}
	return id
}

// ticketAfterTask is the step launch runs between the ticket's first turn and opening the TUI.
func ticketAfterTask(home, bin string, cfg config.Config) func(ctx context.Context, id string) {
	return func(ctx context.Context, id string) {
		ticketReviewLoop(ctx, codeforgeGate(home, bin, cfg), sessionTurn(home, bin, id), workingTree, os.Stderr)
	}
}
