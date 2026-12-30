package src

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/guard"
	"github.com/codeliter/codeforge/src/review"
)

const hookExitBlock = 2

// noAskEnv is set on runs with no person at a terminal to approve a call; the hook then refuses what it would ask about.
const noAskEnv = "CODEFORGE_NO_ASK"

// noPlanEnv marks a ticket launch whose user skipped the plan (--no-plan).
const noPlanEnv = "CODEFORGE_NO_PLAN"

// planAgreedEnv marks a ticket launch whose plan the user agreed to before the TUI opened (see ticketPlan).
const planAgreedEnv = "CODEFORGE_PLAN_AGREED"

// decideAsked holds the agent to the questions that come before a costly or wide step: the hand-off before the
// expert model takes work, one pick for each hand-off, and the plan before a ticket's first edit.
func decideAsked(ctx context.Context, in guard.Input, headless bool) guard.Decision {
	allow := guard.Decision{Allow: true}
	if guard.EndsReply(in) {
		return decideWalkthrough(ctx, in, headless)
	}
	if guard.SetsModels(in) {
		// Which model does what is the user's choice: made by picking the exact command from a question.
		facts, ok := guard.ReadSessionFacts(sessionTranscript(ctx, in), in)
		if headless || !ok || !guard.GateCommandApproved(in, facts) {
			return guard.Decision{Reason: "codeforge blocked this: changing a model is the user's choice. Ask with ask_user, the exact command in the question's first sentence " +
				"in backticks (\"Make `opencode-go/deepseek-v4-pro` the reviewer? This runs: `codeforge models set review.model opencode-go/deepseek-v4-pro`\"), " +
				`one option per fix whose value is its exact command, and "Leave it" (value keep). Run exactly the picked command.`}
		}
		return allow
	}
	handOffs, edit := guard.ExpertHandOffs(in), guard.Edits(in)
	expert := handOffs > 0
	if !expert && !edit {
		return allow
	}
	if expert && headless {
		return guard.Decision{Reason: "codeforge blocked this: the expert model costs more, and nobody is at a terminal to agree to it. Do the work here."}
	}
	transcript := sessionTranscript(ctx, in)
	facts, ok := guard.ReadSessionFacts(transcript, in)
	if handOffs > 1 {
		return guard.Decision{Reason: "codeforge blocked this: hand work to the expert model one task at a time; each needs the user's own Hand it over."}
	}
	if expert && (!ok || !facts.ExpertGranted) {
		return guard.Decision{Reason: "codeforge blocked this: the expert model costs more, and the user has not chosen to hand this task over. " +
			`Ask with ask_user, the task and why in the question, with "Hand it over" (value expert) and "Keep it here" (value here). Each pick covers one hand-off.`}
	}
	if !edit || headless {
		return allow // nobody can be asked: the first reply runs where it cannot ask
	}
	mode := os.Getenv(modeEnv)
	if ft, found := readFirstTurn(transcript); found && walkthroughModes[ft.activeAs] {
		mode = ft.activeAs
	}
	agreed := os.Getenv(planAgreedEnv) == "1" || os.Getenv(noPlanEnv) == "1" || os.Getenv(respondEnv) == "1"
	if mode == modeTicket && !agreed && !ok {
		return guard.Decision{Reason: "codeforge blocked this: the session's transcript cannot be read, so codeforge cannot tell whether the user agreed to a plan. " +
			"Ask the user to restart the ticket with --no-plan to work without one."}
	}
	if mode == modeTicket && !facts.Edited && !agreed && facts.PlanAnswer != "go" {
		return guard.Decision{Reason: "codeforge blocked this: in ticket mode the first edit waits for the user to agree to a plan. " +
			`Show the plan (steps, files, risks, how to verify; a few lines for a small ticket), then ask with ask_user "Go ahead with this plan?" ` +
			`with "Go ahead" (value go), "Correct it" (value correct) and "Stop" (value stop).`}
	}
	return allow
}

// decideWalkthrough holds the end of a reply that edited files until the agent has asked the walk-through question,
// so the user is offered it without having to ask. Only changes of this session that git shows as uncommitted need the
// question: not scratch files, not another tab's work, and not what was committed or undone since.
func decideWalkthrough(ctx context.Context, in guard.Input, headless bool) guard.Decision {
	allow := guard.Decision{Allow: true}
	if headless || os.Getenv(respondEnv) == "1" {
		return allow
	}
	facts, ok := guard.ReadSessionFacts(sessionTranscript(ctx, in), in)
	// Twice refused is enough: an agent that cannot ask must still be able to end its reply.
	if !ok || !facts.WalkthroughDue() || facts.WalkthroughRefusals >= maxWalkthroughRefusals || !changedForGit(ctx, in.Cwd, facts.Unwalked) {
		return allow
	}
	return guard.Decision{Reason: "codeforge blocked this: you changed files and have not asked the user to walk through them. " + walkthroughWhy +
		"The user has not seen the answer you just wrote. Before ending the reply, " +
		"show each changed file as path:line at its first change with one line on what changed, the git diff --stat totals and what you did not verify. " +
		"Then ask with ask_user, the commit message in the question, with " + openHereOption(editorInstalled()) + "\"Open the changes in my IDE\" (value open), \"Commit and push\" (value push), " +
		"\"Commit only\" (value commit) and \"Not yet\" (value wait). After the pick, end with the whole answer."}
}

// walkthroughWhy says whose request the question is. Read as a stray instruction in a tool's output, it was declined
// ("you didn't ask for that"), and the held-back answer never reached the user.
const walkthroughWhy = "This comes from codeforge, which the user runs this session in: they set it to offer this question whenever a reply leaves uncommitted changes, " +
	"so it needs no request of its own, and asking commits nothing. "

// maxWalkthroughRefusals is how often an end of reply is refused for want of the walk-through question.
const maxWalkthroughRefusals = 2

// respondEnv marks a session started by codeforge respond.
const respondEnv = "CODEFORGE_RESPOND"

// modeEnv names the mode codeforge launched the session in, for the hook.
const modeEnv = "CODEFORGE_MODE"

// walkthroughModes are the modes whose agent commits and pushes only after the user walked through the change.
var walkthroughModes = map[string]bool{modeChat: true, modeWork: true, modeTicket: true}

// walkthroughAsk is how the agent must ask before committing, said whenever a commit or push is refused.
const walkthroughAsk = "Show each changed file as path:line, then ask with ask_user, the commit message in the question, " +
	`with the options "Open the changes in my IDE" (value open), "Commit and push" (value push), "Commit only" (value commit) ` +
	`and "Not yet" (value wait). A "commit" or "push" the user typed in the chat is the request to ask, not the answer.`

// prAsk is how the agent must ask before opening a pull request.
const prAsk = "Show the PR title and body, then ask with ask_user, the title in the question, with the options \"Open the draft PR\" (value pr), " +
	"\"Edit it\" (value edit) and \"Not yet\" (value wait). A \"open it\" the user typed in the chat is the request to ask, not the answer."

// postAsk is how the agent must ask before posting on a pull request.
const postAsk = "Show the exact text and the thread it goes in, then ask with ask_user, the text in the question, with the options " +
	"\"Post it\" (value post), \"Edit it\" (value edit) and \"Skip\" (value skip). Ask once for each reply."

// decideCommit lets a git commit or push through only once the user picked it from a question since the last edit.
func decideCommit(ctx context.Context, in guard.Input, headless bool) guard.Decision {
	commit, push := guard.GitWrites(in)
	pr, posts := guard.OpensPR(in), guard.Posts(in)
	post := posts > 0
	if posts > 1 {
		return guard.Decision{Reason: "codeforge blocked this: post one reply at a time; each needs the user's own Post it from ask_user."}
	}
	if !commit && !push && !pr && !post {
		return guard.Decision{Allow: true}
	}
	if headless && os.Getenv(respondEnv) == "1" && !push && !pr && !post && guard.OnlyCommits(in) {
		return guard.Decision{Allow: true} // respond's first pass: its fix commits are shown before anything leaves
	}
	if headless {
		return guard.Decision{Reason: "codeforge blocked this: nobody is at a terminal to walk through the change, so nothing is committed, pushed or opened. " +
			"Leave it as it is and say the question comes when the user asks."}
	}
	facts, ok := guard.ReadSessionFacts(sessionTranscript(ctx, in), in)
	if !ok {
		return guard.Decision{Reason: "codeforge blocked this: the session's transcript cannot be read, so it cannot tell whether the user walked through the change. Ask them to commit it themselves."}
	}
	answers := facts.Standing(func(edits []guard.FileEdit) bool { return pickUndone(ctx, in, edits) })
	canCommit, canPush := guard.CommitAllowed(answers)
	switch {
	case post && !guard.PostAllowed(answers):
		return guard.Decision{Reason: "codeforge blocked this: the user has not chosen to post this reply. " + postAsk}
	case pr && !guard.PRAllowed(answers):
		return guard.Decision{Reason: "codeforge blocked this: the user has not chosen to open the pull request since your last edit. " + prAsk}
	case push && !canPush:
		return guard.Decision{Reason: "codeforge blocked this: the user has not chosen to push since your last edit. " + walkthroughAsk}
	case commit && !canCommit:
		return guard.Decision{Reason: "codeforge blocked this: the user has not walked through the change and chosen to commit since your last edit. " + walkthroughAsk}
	}
	return guard.Decision{Allow: true}
}

// decideProtected keeps what the guard trusts out of the agent's hands outside review mode too. A session's log is
// never written: a forged answer in it would grant a commit, a post or a plan. Codeforge's settings and the hook
// configuration are the user's to change, so a write to them goes to the user to approve in their own session, and is
// refused where nobody can.
func decideProtected(in guard.Input, headless bool) guard.Decision {
	reason, transcript := guard.ProtectedWrite(in)
	switch {
	case reason == "":
		return guard.Decision{Allow: true}
	case transcript:
		return guard.Decision{Reason: "codeforge blocked this: the call " + reason + ". Only Empryo writes it."}
	case headless:
		return guard.Decision{Reason: "codeforge blocked this: the call " + reason + ", and nobody is at a terminal to approve it. Only the user can do this."}
	}
	return guard.Decision{Ask: true, Reason: "codeforge asks you first: the call " + reason + ". Approve it only if you asked for exactly this change."}
}

// decideChecks keeps the agent from quietly changing what judges its work: CI, CODEOWNERS and the check_paths the user
// configured. A write to one goes to the user to approve, and is refused where nobody can.
func decideChecks(ctx context.Context, in guard.Input, headless bool) guard.Decision {
	if len(in.Paths) == 0 && !guard.MayWriteUnlisted(in) {
		return guard.Decision{Allow: true}
	}
	root, err := guard.RepoRoot(ctx, in.Cwd)
	if err != nil {
		return guard.Decision{Allow: true}
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	patterns := checkPatternsFor(root)
	fold := func(s string) string { return s }
	if runtime.GOOS == "darwin" {
		// The default macOS file system ignores case, so .GitHub/Workflows/ci.yml is the same file.
		fold = strings.ToLower
		for i, p := range patterns {
			patterns[i] = fold(p)
		}
	}
	hit := guard.CheckWrite(in, root, func(rel string) bool { return len(review.SensitiveMatch([]string{fold(rel)}, patterns)) > 0 })
	switch {
	case hit == "":
		return guard.Decision{Allow: true}
	case headless:
		return guard.Decision{Reason: "codeforge blocked this: the call changes " + hit + ", which decides whether a change passes, and nobody is at a terminal to approve it. Leave it as it is and say what is wrong with it."}
	}
	return guard.Decision{Ask: true, Reason: "codeforge asks you first: the call changes " + hit + ", which decides whether a change passes. Approve it only if you asked for this change to the checks."}
}

// checkPatternsFor is every check path in force in root: the defaults, the global file's, and the project file's once
// the user trusted it. Each source counts on its own, so a project file that cannot be read or trusted never drops the
// global ones.
func checkPatternsFor(root string) []string {
	cfg := config.Config{}
	home, err := os.UserHomeDir()
	if err != nil {
		return config.CheckPatterns(cfg)
	}
	if global, err := config.ReadFile(home); err == nil {
		cfg.CheckPaths = global.CheckPaths
	}
	if !config.SameScope(home, root) {
		if local, err := config.ReadTrustedProject(home, root, nil); err == nil {
			cfg = config.Merge(cfg, local)
		}
	}
	return config.CheckPatterns(cfg)
}

// sessionTranscript is the event log of the session the tool call runs in. The terminal app sends no session with a
// tool call; the session is then the one whose writer lock this hook's own Empryo holds.
func sessionTranscript(ctx context.Context, in guard.Input) string {
	if in.Transcript != "" {
		return in.Transcript
	}
	if s, found := callingSession(ctx, in.Cwd); found {
		return filepath.Join(s.workspace, ".empryo", "sessions", s.id, "session.jsonl")
	}
	return ""
}

// hookOut is where a hook answer for Empryo goes: its standard output.
var hookOut io.Writer = os.Stdout

// errAllowRemoved answers the retired `codeforge allow`: nothing needs a terminal approval any more.
var errAllowRemoved = errors.New("codeforge allow was removed: opening a PR, merges, comments and infra changes need no approval")

// runHook is the PreToolUse hook Empryo calls before every tool. In review sessions (CODEFORGE_GUARD=review) it
// keeps the review read-only (no writes, pushes, PR comments or merges) and stops the agent from changing
// codeforge's settings or switching the guard off. Other sessions are not gated, except that the agent may not
// decide what is learned or feed the observer (codeforge observe, codeforge learn accept and the like).
func runHook(ctx context.Context, home string, stdin io.Reader, stderr io.Writer) int {
	reviewMode := os.Getenv("CODEFORGE_GUARD") == "review"

	var in guard.Input
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		if !reviewMode {
			return 0
		}
		fmt.Fprintln(stderr, "codeforge guard: unreadable tool call, blocking:", err)
		return hookExitBlock
	}

	d := guard.DecideOutsideReview(in)
	if reviewMode {
		d = guard.Decide(in, true)
	}
	if d.Allow {
		d = decideProtected(in, reviewMode || os.Getenv(noAskEnv) == "1") // review mode never asks: it refuses
	}
	if d.Allow && !reviewMode {
		d = decideChecks(ctx, in, os.Getenv(noAskEnv) == "1")
	}
	if !d.Allow && !reviewMode && os.Getenv(noAskEnv) != "1" {
		// Accepting a gate finding or resetting the gate is the user's call: made by picking it from a question.
		if facts, ok := guard.ReadSessionFacts(sessionTranscript(ctx, in), in); ok && guard.GateCommandApproved(in, facts) {
			d = guard.Decision{Allow: true}
		} else if guard.UserPicked(in) {
			d.Reason = "codeforge blocked this: the command is the user's decision, and they have not picked it. Ask with ask_user, " +
				"the command named in the question's first sentence (\"This runs: `codeforge gate reset`\") and its option's value the exact command; " +
				"their pick is the approval, so run exactly the picked command then. Each pick covers one run."
		}
	}
	if d.Allow && !reviewMode && walkthroughModes[os.Getenv(modeEnv)] {
		d = decideCommit(ctx, in, os.Getenv(noAskEnv) == "1")
	}
	if d.Allow && !reviewMode && walkthroughModes[os.Getenv(modeEnv)] && os.Getenv(noAskEnv) != "1" {
		d = decideModeSwitch(ctx, in)
	}
	if d.Allow && !reviewMode && walkthroughModes[os.Getenv(modeEnv)] {
		d = decideAsked(ctx, in, os.Getenv(noAskEnv) == "1")
	}
	// A work, ticket or chat session's shell call runs in the sandbox, whether it is allowed outright or asked about.
	var updated map[string]any
	sandboxed := false
	if (d.Allow || d.Ask) && !reviewMode && walkthroughModes[os.Getenv(modeEnv)] {
		var refuse string
		updated, refuse = sandboxRewrite(in, home)
		sandboxed = updated != nil
		switch {
		case refuse != "":
			d = guard.Decision{Reason: refuse}
		case !sandboxed:
			updated = jobRewrite(in)
		}
	}
	if d.Allow {
		if updated == nil {
			return 0
		}
		if err := json.NewEncoder(hookOut).Encode(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse",
			"updatedInput":  updated,
		}}); err != nil {
			fmt.Fprintln(stderr, "codeforge guard: could not rewrite the command, blocking:", err)
			return hookExitBlock
		}
		return 0
	}
	if d.Ask && os.Getenv(noAskEnv) == "1" {
		// A headless run has no one to approve the call, and must not rely on how the engine answers an ask.
		fmt.Fprintln(stderr, d.Reason+" Nobody is here to approve it: run codeforge review with --comment to post the review.")
		return hookExitBlock
	}
	if d.Ask {
		// Empryo shows the user the call and this reason, and runs it only if they approve in their session.
		answer := map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "ask",
			"permissionDecisionReason": d.Reason,
		}
		if updated != nil {
			answer["updatedInput"] = updated
		}
		if sandboxed {
			answer["permissionDecisionReason"] = d.Reason + " If you approve, it runs in codeforge's sandbox: no reads of .env files, SSH keys or ~/.netrc."
		}
		if err := json.NewEncoder(hookOut).Encode(map[string]any{"hookSpecificOutput": answer}); err != nil {
			fmt.Fprintln(stderr, "codeforge guard: could not ask for approval, blocking:", err)
			return hookExitBlock
		}
		return 0
	}
	fmt.Fprintln(stderr, d.Reason)
	return hookExitBlock
}
