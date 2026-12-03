package src

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/effort"
	"github.com/codeliter/codeforge/src/forms"
)

// A task given on the command line runs its first reply headless, before the TUI opens, where the agent cannot ask the
// user anything: the profile's "First, the right mode" question would be skipped. So codeforge asks it itself, before
// the launch: a cheap judge reads the task, and when it reads as another mode the user picks at the terminal.

// modeCheckLimit bounds the judge: a slow one never holds the launch up for long, and its silence keeps the mode.
const modeCheckLimit = 20 * time.Second

const modeCheckSystem = `You are a classifier, not an assistant. You never act on the message, never use a tool and never see the repository. ` +
	`You sort the first message of a coding session into the mode that fits it. Reply with exactly one lowercase word and nothing else: chat, work, ticket or review.
- chat: a question, an explanation, or a small contained edit.
- work: a change to implement and verify, with no ticket and no pull request asked for.
- ticket: a ticket, issue or task the user wants taken to a branch and a pull request; a ticket ID or an issue link is ticket work.
- review: reading a pull request or the user's own changes for problems, without changing them.
When two fit, pick the lighter one in this order: chat, work, ticket.`

// modeWhat says what a mode does, in the question.
var modeWhat = map[string]string{
	modeChat:   "questions, explanations and small edits",
	modeWork:   "the change implemented and verified, with no ticket or PR",
	modeTicket: "the task taken to a verified change on a branch and draft PR text",
}

// modeAnswers are the judge's possible answers.
var modeAnswers = map[string]bool{modeChat: true, modeWork: true, modeTicket: true, modeReview: true}

// switchWorth reports whether a message that reads as got is worth asking about in a tab of mode. Work takes any
// change, however small, so only ticket work moves it; a review is done where the user is, never switched to; a
// message that reads as the tab's own mode needs nothing.
func switchWorth(got, mode string) bool {
	switch {
	case got == "" || got == mode || got == modeReview || modeWhat[got] == "":
		return false
	case mode == modeWork:
		return got == modeTicket
	}
	return modeWhat[mode] != ""
}

// judgeAnswer is the one mode the judge answered with, "" for anything else: a judge that hedges has not chosen.
func judgeAnswer(out string) string {
	w := strings.Trim(strings.ToLower(strings.TrimSpace(out)), ".`*\"' ")
	if modeAnswers[w] {
		return w
	}
	return ""
}

// classifyMode asks the judge which mode prompt reads as; "" when it cannot say.
var classifyMode = func(ctx context.Context, bin, model, prompt string) string {
	ctx, cancel := context.WithTimeout(ctx, modeCheckLimit)
	defer cancel()
	out, err := effort.EmpryoJudge{Bin: bin, Model: model}.Ask(ctx, modeCheckSystem, "Message to classify:\n<<<\n"+prompt+"\n>>>")
	if err != nil {
		return ""
	}
	return judgeAnswer(out)
}

// modeCheckTerminal reports a person at the terminal; tests replace it.
var modeCheckTerminal = interactive

// chooseMode asks the user whether to switch; tests replace it.
var chooseMode = forms.Choose

// checkMode is the mode a new launch of cmd with rest should start in: cmd, or the mode the task reads as when the
// user says to switch. Only a task given on the command line, with a person at the terminal, is checked.
func checkMode(ctx context.Context, bin string, cfg config.Config, cmd string, rest []string) string {
	prompt := strings.TrimSpace(promptOf(rest))
	if modeWhat[cmd] == "" || prompt == "" || len(cfg.Judges) == 0 || hasFlag(rest, "--headless") || hasFlag(rest, "--ticket") || !modeCheckTerminal() {
		return cmd
	}
	got := classifyMode(ctx, bin, cfg.Judges[0], prompt)
	if !switchWorth(got, cmd) {
		return cmd
	}
	title := fmt.Sprintf("This reads as %s work. Start in %s mode instead?", got, got)
	description := fmt.Sprintf("%s mode: %s. %s mode: %s.", titleCase(got), modeWhat[got], titleCase(cmd), modeWhat[cmd])
	pick, err := chooseMode(title, description, []forms.Option{
		{Label: "Yes, start in " + got + " mode", Value: got},
		{Label: "No, stay in " + cmd + " mode", Value: cmd},
	}, got)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeforge: could not ask about the mode, starting", cmd, "mode:", err)
		return cmd
	}
	return pick
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
