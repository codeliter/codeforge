package src

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/guard"
)

// modeSession writes a session whose first prompt came from surface, with the tab running as agent, and returns its
// transcript; asked adds an ask_user call.
func modeSession(t *testing.T, prompt, surface, agent string, asked bool) string {
	t.Helper()
	dir := t.TempDir()
	entry, err := json.Marshal(map[string]any{"k": "inbox", "op": "put", "entry": map[string]any{"role": "prompt", "prompt": prompt, "origin": map[string]string{"surface": surface}}})
	require.NoError(t, err)
	log := string(entry) + "\n"
	if asked {
		log += `{"k":"tool-start","toolCallId":"q","name":"run_tool","args":{"name":"ask_user","args":{"question":"Switch?","options":[{"label":"Yes, switch to ticket"},{"label":"No, stay in chat"}]}}}` + "\n"
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(log), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"activeTabId":"a","tabs":[{"id":"a","agent":"`+agent+`"}]}`), 0o600))
	return filepath.Join(dir, "session.jsonl")
}

func TestModeHintFor(t *testing.T) {
	require.Empty(t, modeHintFor(modeChat, modeChat), "the message fits the tab")
	require.Empty(t, modeHintFor("", modeChat), "the judge could not say")
	hint := modeHintFor(modeTicket, modeChat)
	require.Contains(t, hint, "reads as ticket work, and this tab is chat mode")
	require.Contains(t, hint, `"Yes, switch to ticket"`)
	require.Contains(t, hint, `"No, stay in chat"`)
}

func TestSwitchWorth(t *testing.T) {
	for _, tc := range []struct {
		got, mode string
		want      bool
	}{
		{modeTicket, modeChat, true}, {modeWork, modeChat, true}, {modeChat, modeChat, false},
		{modeChat, modeWork, false}, // a small change is work's too
		{modeTicket, modeWork, true},
		{modeChat, modeTicket, true}, {modeWork, modeTicket, true},
		{modeReview, modeTicket, false}, {modeReview, modeChat, false}, // a review is done in place
		{"", modeChat, false},
	} {
		require.Equal(t, tc.want, switchWorth(tc.got, tc.mode), "%s in a %s tab", tc.got, tc.mode)
	}
}

func TestJudgeAnswer_OnlyAClearChoiceCounts(t *testing.T) {
	for out, want := range map[string]string{
		"ticket": modeTicket, " Work.\n": modeWork, "`chat`": modeChat, "review": modeReview,
		"I cannot decide between chat and work": "", "chat or work": "", "": "", "ticket mode": "",
	} {
		require.Equal(t, want, judgeAnswer(out), out)
	}
}

func TestAsksToSwitch_OnlyTheModeQuestionCounts(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args string
		want             bool
	}{
		{"the mode question", "ask_user", `{"options":[{"label":"Yes, switch to ticket"},{"label":"No, stay in chat"}]}`, true},
		{"through run_tool", "run_tool", `{"name":"ask_user","args":{"options":[{"label":"Yes, switch to work"}]}}`, true},
		{"another question", "ask_user", `{"question":"Which acceptance tests?","options":[{"label":"Unit"},{"label":"E2E"}]}`, false},
		{"switch to something that is no mode", "ask_user", `{"options":[{"label":"Yes, switch to the staging database"}]}`, false},
		{"a switch", "profiles", `{"action":"select","name":"codeforge-ticket"}`, true},
		{"a profiles list", "profiles", `{"action":"list"}`, false},
	} {
		require.Equal(t, tc.want, asksToSwitch(tc.tool, json.RawMessage(tc.args)), tc.name)
	}
}

func TestPostEdit_RemindsTheAgentAfterAnEdit(t *testing.T) {
	repo := committedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a.go"), []byte("package b\n"), 0o600))
	run := func(mode, tool, args string) string {
		t.Setenv(modeEnv, mode)
		t.Setenv(noAskEnv, "")
		t.Setenv(respondEnv, "")
		r, w, err := os.Pipe()
		require.NoError(t, err)
		_, err = w.WriteString(`{"hook_event_name":"PostToolUse","tool_name":"` + tool + `","cwd":"` + repo + `","tool_input":` + args + `}`)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		oldIn, oldOut := os.Stdin, hookOut
		var out strings.Builder
		os.Stdin, hookOut = r, &out
		t.Cleanup(func() { os.Stdin, hookOut = oldIn, oldOut })
		require.Equal(t, 0, PostEdit(t.Context()))
		os.Stdin, hookOut = oldIn, oldOut
		return out.String()
	}
	require.Contains(t, run(modeWork, "edit_file", `{"path":"a.go"}`), "Open the changes in my IDE")
	require.Contains(t, run(modeTicket, "shell", `{"command":"printf x > a.go"}`), "codeforge-walkthrough")
	require.Empty(t, run(modeWork, "edit_file", `{"path":".empryo/tmp/x.sh"}`), "a scratch file is nothing to walk through")
	require.Empty(t, run(modeWork, "grep", `{"pattern":"x"}`), "a read is no edit")
	require.Empty(t, run("respond", "edit_file", `{"path":"a.go"}`), "respond's view shows its fixes itself")
}

func TestModeHint_IntroducesTheHooksWhereNoProfileDoes(t *testing.T) {
	run := func(agent, mode, respond, noAsk string) string {
		t.Setenv(modeEnv, mode)
		t.Setenv(modeJudgeEnv, "")
		t.Setenv(noAskEnv, noAsk)
		t.Setenv(respondEnv, respond)
		payload, err := json.Marshal(map[string]string{"prompt": "fix the alert", "transcript_path": modeSession(t, "hello", "tui", agent, false)})
		require.NoError(t, err)
		r, w, err := os.Pipe()
		require.NoError(t, err)
		_, err = w.Write(payload)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		oldIn, oldOut := os.Stdin, hookOut
		defer func() { os.Stdin, hookOut = oldIn, oldOut }()
		var out strings.Builder
		os.Stdin, hookOut = r, &out
		require.Equal(t, 0, ModeHint(t.Context()))
		return out.String()
	}
	require.Contains(t, run("", modeWork, "", ""), "codeforge-hooks", "a tab with no profile")
	require.Empty(t, run("codeforge-work", modeWork, "", ""), "the profile's own prompt says it")
	require.Empty(t, run("", "", "", ""), "a session codeforge did not start")
	require.Empty(t, run("", modeWork, "1", ""), "respond asks no walk-through")
	require.Empty(t, run("", modeWork, "", "1"), "nobody to ask")
}

func TestFirstMessage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	require.True(t, firstMessage(path), "no transcript yet")
	require.NoError(t, os.WriteFile(path, []byte(`{"k":"meta"}`+"\n"), 0o600))
	require.True(t, firstMessage(path))
	require.NoError(t, os.WriteFile(path, []byte(`{"k":"user","ui":{"content":"hi"}}`+"\n"), 0o600))
	require.False(t, firstMessage(path))
}

func TestDecideModeSwitch_TheAgentAsksBeforeWorkingOnAFirstMessageForAnotherMode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(modeJudgeEnv, "x/judge")
	old := classifyMode
	t.Cleanup(func() { classifyMode = old })
	reads := modeTicket
	calls := 0
	classifyMode = func(context.Context, string, string, string) string { calls++; return reads }
	oldBin := modeJudgeBin
	t.Cleanup(func() { modeJudgeBin = oldBin })
	modeJudgeBin = func() (string, error) { return "empryo", nil }
	for _, tc := range []struct {
		name, surface, agent, tool, reads string
		asked, blocked                    bool
	}{
		{"a ticket typed in a chat tab", "tui", "codeforge-chat", "grep", modeTicket, false, true},
		{"asking is never held back", "tui", "codeforge-chat", "ask_user", modeTicket, false, false},
		{"once asked, the work goes on", "tui", "codeforge-chat", "grep", modeTicket, true, false},
		{"the message fits the tab", "tui", "codeforge-ticket", "grep", modeTicket, false, false},
		{"a first message sent at launch was checked then", "headless", "codeforge-chat", "grep", modeTicket, false, false},
		{"the judge cannot say", "tui", "codeforge-chat", "grep", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads = tc.reads
			in := guard.Input{Tool: tc.tool, Args: json.RawMessage(`{}`), Transcript: modeSession(t, "can you implement this ticket ENG-412?", tc.surface, tc.agent, tc.asked)}
			d := decideModeSwitch(t.Context(), in)
			require.Equal(t, !tc.blocked, d.Allow, d.Reason)
			if tc.blocked {
				require.Contains(t, d.Reason, "reads as ticket work, and this tab is chat mode")
				require.Contains(t, d.Reason, "profiles select codeforge-ticket")
			}
		})
	}
	// Settled once, the session is never judged again.
	reads = modeChat
	in := guard.Input{Tool: "grep", Args: json.RawMessage(`{}`), Transcript: modeSession(t, "why?", "tui", "codeforge-chat", false)}
	decideModeSwitch(t.Context(), in)
	before := calls
	require.True(t, decideModeSwitch(t.Context(), in).Allow)
	require.Equal(t, before, calls)
}

func TestWalkthroughReminder_OffersOpenHereOnlyWithTheEditor(t *testing.T) {
	require.Contains(t, walkthroughReminder(true), "\"Open here\" (value here")
	require.Contains(t, walkthroughReminder(true), "codeforge open --changes --print")
	require.NotContains(t, walkthroughReminder(false), "Open here")
	require.Contains(t, walkthroughReminder(false), "\"Open the changes in my IDE\" (value open)")
}

func TestEditorDisabled_ReadsEmpryosDisabledTools(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "config.json")
		require.NoError(t, os.WriteFile(p, []byte(s), 0o600))
		return p
	}
	require.True(t, editorDisabled(write(`{"disabledTools": ["editor"]}`)))
	require.False(t, editorDisabled(write(`{"disabledTools": []}`)))
	require.False(t, editorDisabled(write(`not json`)))
	require.False(t, editorDisabled(filepath.Join(dir, "missing.json")))
}
