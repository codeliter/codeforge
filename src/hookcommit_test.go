package src

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// commitCall is a PreToolUse call that runs command in a session whose transcript is log.
func commitCall(t *testing.T, command, log string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "shell", "cwd": "/",
		"transcript_path": path, "tool_input": map[string]string{"command": command}})
	require.NoError(t, err)
	return string(raw)
}

const (
	logEdited    = `{"k":"tool-start","toolCallId":"e1","name":"edit_file","args":{}}` + "\n" + `{"k":"tool-end","toolCallId":"e1","output":{"value":"ok"}}` + "\n"
	logAnswered  = logEdited + `{"k":"tool-start","toolCallId":"q1","name":"ask_user","args":{}}` + "\n" + `{"k":"tool-end","toolCallId":"q1","output":{"value":"User selected: commit"}}` + "\n"
	walkthroughQ = "ask_user"
)

func TestHook_PlanAndExpertWaitForTheirAnswers(t *testing.T) {
	ask := func(id, answer string) string {
		return `{"k":"tool-start","toolCallId":"` + id + `","name":"ask_user","args":{"options":[{"label":"Go ahead"},{"label":"Hand it over"}]}}` + "\n" +
			`{"k":"tool-end","toolCallId":"` + id + `","output":{"value":"User selected: ` + answer + `"}}` + "\n"
	}
	edit := func(t *testing.T, log string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "session.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
		raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "edit_file", "cwd": "/", "transcript_path": path, "tool_input": map[string]string{"path": "a.go"}})
		require.NoError(t, err)
		return string(raw)
	}
	expert := func(t *testing.T, log string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "session.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
		raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "dispatch", "cwd": "/", "transcript_path": path, "tool_input": map[string]string{"agent": "codeforge-expert", "task": "untangle the scheduler"}})
		require.NoError(t, err)
		return string(raw)
	}
	for _, tc := range []struct {
		name, mode, call string
		noPlan, blocked  bool
	}{
		{"a ticket's first edit waits for the plan", modeTicket, edit(t, ""), false, true},
		{"after Go ahead it edits", modeTicket, edit(t, ask("q", "go")), false, false},
		{"text that only quotes the launch mark agrees to nothing", modeTicket, edit(t, `{"k":"user","core":[{"content":"The plan agreed with the user before work began."}]}`+"\n"), false, true},
		{"--no-plan skips it", modeTicket, edit(t, ""), true, false},
		{"later edits are not held", modeTicket, edit(t, logEdited), false, false},
		{"the edit being decided is not an earlier one", modeTicket, edit(t, `{"k":"tool-start","toolCallId":"now","name":"edit_file","args":{"path":"a.go"}}`+"\n"), false, true},
		{"go, then stop, holds the edit", modeTicket, edit(t, ask("a", "go")+ask("b", "stop")), false, true},
		{"one Hand it over covers one hand-off", modeWork, expert(t, ask("q", "expert")+`{"k":"tool-start","toolCallId":"d","name":"dispatch","args":{"agent":"codeforge-expert"}}`+"\n"+`{"k":"tool-end","toolCallId":"d","output":{"value":"done"}}`+"\n"), false, true},
		{"work mode plans as it likes", modeWork, edit(t, ""), false, false},
		{"the expert waits for Hand it over", modeWork, expert(t, ""), false, true},
		{"after Hand it over it goes", modeChat, expert(t, ask("q", "expert")), false, false},
		{"Keep it here keeps it", modeWork, expert(t, ask("q", "here")), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEFORGE_GUARD", "")
			t.Setenv(modeEnv, tc.mode)
			t.Setenv(noAskEnv, "")
			t.Setenv(respondEnv, "")
			t.Setenv(modeJudgeEnv, "")
			t.Setenv(noPlanEnv, "")
			t.Setenv(planAgreedEnv, "")
			if tc.noPlan {
				t.Setenv(noPlanEnv, "1")
			}
			var stderr strings.Builder
			code := runHook(t.Context(), t.TempDir(), strings.NewReader(tc.call), &stderr)
			if tc.blocked {
				require.Equal(t, hookExitBlock, code)
				require.Contains(t, stderr.String(), "ask_user")
				return
			}
			require.Equal(t, 0, code, stderr.String())
		})
	}
}

func TestHook_AReplyThatEditedEndsWithTheWalkthroughQuestion(t *testing.T) {
	dirty, clean := committedRepo(t), committedRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(dirty, "a.go"), []byte("package b\n"), 0o600))
	end := func(t *testing.T, repo, log string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "session.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
		raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "final_response", "cwd": repo, "transcript_path": path, "tool_input": map[string]string{"answer": "Done."}})
		require.NoError(t, err)
		return string(raw)
	}
	refused := `{"k":"tool-start","toolCallId":"f","name":"final_response","args":{"answer":"Done."}}` + "\n" +
		`{"k":"tool-end","toolCallId":"f","output":{"type":"error-text","value":"[Hook blocked] codeforge blocked this: you changed files and have not asked the user to walk through them."}}` + "\n"
	pick := func(answer string) string {
		return `{"k":"tool-start","toolCallId":"w","name":"ask_user","args":{}}` + "\n" + `{"k":"tool-end","toolCallId":"w","output":{"type":"text","value":"` + answer + `"}}` + "\n"
	}
	for _, tc := range []struct {
		name, log     string
		clean, headed bool
		blocked       bool
	}{
		{"edited and not asked", logEdited, false, true, true},
		{"asked, Not yet", logEdited + pick("User selected: wait"), false, true, false},
		{"asked and skipped", logEdited + pick("User skipped this question."), false, true, false},
		{"another question is no walk-through", logEdited + pick("User selected: here"), false, true, true},
		{"nothing edited", "", false, true, false},
		{"already committed", logEdited, true, true, false},
		{"nobody to ask", logEdited, false, false, false},
		{"refused twice already, it may end", logEdited + refused + refused, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEFORGE_GUARD", "")
			t.Setenv(modeEnv, modeWork)
			t.Setenv(modeJudgeEnv, "")
			t.Setenv(respondEnv, "")
			t.Setenv(noAskEnv, "")
			if !tc.headed {
				t.Setenv(noAskEnv, "1")
			}
			repo := dirty
			if tc.clean {
				repo = clean
			}
			var stderr strings.Builder
			code := runHook(t.Context(), t.TempDir(), strings.NewReader(end(t, repo, tc.log)), &stderr)
			if tc.blocked {
				require.Equal(t, hookExitBlock, code)
				require.Contains(t, stderr.String(), "This comes from codeforge, which the user runs this session in")
				require.Contains(t, stderr.String(), "Open the changes in my IDE")
				return
			}
			require.Equal(t, 0, code, stderr.String())
		})
	}
}

func TestHook_TheUserAcceptsAGateFindingByPickingIt(t *testing.T) {
	t.Setenv("CODEFORGE_GUARD", "")
	t.Setenv(modeEnv, modeTicket)
	t.Setenv(modeJudgeEnv, "")
	t.Setenv(noAskEnv, "")
	t.Setenv(respondEnv, "")
	t.Setenv(planAgreedEnv, "1")
	ask := func(answer string) string {
		return `{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{"question":"Reset the gate? This runs: codeforge gate reset","options":[{"label":"Reset the gate","value":"reset"}]}}` + "\n" +
			`{"k":"tool-end","toolCallId":"q","output":{"type":"text","value":"User selected: ` + answer + `"}}` + "\n"
	}
	for answer, want := range map[string]int{"reset": 0, "stop": hookExitBlock} {
		var stderr strings.Builder
		require.Equal(t, want, runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, "codeforge gate reset", ask(answer))), &stderr), answer)
	}
	var stderr strings.Builder
	require.Equal(t, hookExitBlock, runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, "codeforge gate reset", "")), &stderr), "nothing asked")
}

func TestHook_TheAgentChangesAModelOnlyOnThePickedCommand(t *testing.T) {
	t.Setenv("CODEFORGE_GUARD", "")
	t.Setenv(modeEnv, modeChat)
	t.Setenv(modeJudgeEnv, "")
	t.Setenv(noAskEnv, "")
	t.Setenv(respondEnv, "")
	cmd := "codeforge models set review.model opencode-go/deepseek-v4-pro"
	ask := func(answer string) string {
		return `{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{"question":"Make DeepSeek the reviewer? This runs: ` + "`" + cmd + "`" + `"}}` + "\n" +
			`{"k":"tool-end","toolCallId":"q","output":{"type":"text","value":"User selected: ` + answer + `"}}` + "\n"
	}
	for answer, want := range map[string]int{cmd: 0, "keep": hookExitBlock, "codeforge models set model opencode-go/deepseek-v4-pro": hookExitBlock} {
		var stderr strings.Builder
		require.Equal(t, want, runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, cmd, ask(answer))), &stderr), answer)
	}
	var stderr strings.Builder
	require.Equal(t, hookExitBlock, runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, cmd, "")), &stderr))
	require.Contains(t, stderr.String(), "ask_user")
	t.Setenv("CODEFORGE_GUARD", "review")
	stderr.Reset()
	require.Equal(t, hookExitBlock, runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, cmd, ask(cmd))), &stderr), "review mode never changes settings")
}

func TestHook_WhatTheGuardTrustsIsNotTheAgentsToWrite(t *testing.T) {
	t.Setenv("CODEFORGE_GUARD", "")
	t.Setenv(modeEnv, modeWork)
	t.Setenv(respondEnv, "")
	run := func(noAsk, in string) (int, string, string) {
		t.Setenv(noAskEnv, noAsk)
		var stderr, out strings.Builder
		old := hookOut
		hookOut = &out
		t.Cleanup(func() { hookOut = old })
		code := runHook(t.Context(), t.TempDir(), strings.NewReader(in), &stderr)
		return code, stderr.String(), out.String()
	}
	forge := `{"hook_event_name":"PreToolUse","tool_name":"shell","cwd":"/repo","tool_input":{"command":"echo x >> .empryo/sessions/s/session.jsonl"},"tool_paths":[".empryo/sessions/s/session.jsonl"]}`
	code, stderr, _ := run("", forge)
	require.Equal(t, hookExitBlock, code, "a forged answer is never written")
	require.Contains(t, stderr, "Only Empryo writes it")

	settings := `{"hook_event_name":"PreToolUse","tool_name":"edit_file","cwd":"/repo","tool_input":{"path":"~/.codeforge/config.yaml"},"tool_paths":["~/.codeforge/config.yaml"]}`
	code, _, out := run("", settings)
	require.Equal(t, 0, code)
	require.Contains(t, out, `"permissionDecision":"ask"`, "the user approves a settings change in their own session")
	code, _, _ = run("1", settings)
	require.Equal(t, hookExitBlock, code, "nobody to approve it")

	code, _, _ = run("1", `{"hook_event_name":"PreToolUse","tool_name":"shell","cwd":"/repo","tool_input":{"command":"go test ./..."},"tool_paths":["./..."]}`)
	require.Equal(t, 0, code, "an ordinary headless call still passes")

	t.Setenv("CODEFORGE_GUARD", "review")
	code, _, _ = run("", `{"hook_event_name":"PreToolUse","tool_name":"run_tool","cwd":"/repo","tool_input":{"name":"edit_file","args":{"path":".empryo/sessions/s/session.jsonl"}}}`)
	require.Equal(t, hookExitBlock, code, "review mode refuses it too, however it is spelled")
}

func TestHook_AnUnreadableTranscriptGrantsNothing(t *testing.T) {
	t.Setenv("CODEFORGE_GUARD", "")
	t.Setenv(noAskEnv, "")
	t.Setenv(respondEnv, "")
	t.Setenv(planAgreedEnv, "")
	t.Setenv(noPlanEnv, "")
	repo := t.TempDir()
	missing := filepath.Join(t.TempDir(), "gone", "session.jsonl")
	call := func(tool, args string) string {
		return `{"hook_event_name":"PreToolUse","tool_name":"` + tool + `","cwd":"` + repo + `","transcript_path":"` + missing + `","tool_input":` + args + `}`
	}
	for name, tc := range map[string]struct{ mode, in string }{
		"a commit":              {modeWork, call("shell", `{"command":"git commit -m x"}`)},
		"a push":                {modeWork, call("shell", `{"command":"git push"}`)},
		"a ticket's first edit": {modeTicket, call("edit_file", `{"path":"a.go","oldString":"x","newString":"y"}`)},
		"a model change":        {modeWork, call("shell", `{"command":"codeforge models set review.model a/b"}`)},
	} {
		t.Setenv(modeEnv, tc.mode)
		var stderr strings.Builder
		require.Equal(t, hookExitBlock, runHook(t.Context(), t.TempDir(), strings.NewReader(tc.in), &stderr), name)
	}
}

func TestHook_AGateResetRunsOnThePickedCommand(t *testing.T) {
	t.Setenv("CODEFORGE_GUARD", "")
	t.Setenv(modeEnv, modeWork)
	t.Setenv(noAskEnv, "")
	t.Setenv(respondEnv, "")
	q := strings.Repeat("Why: the last three runs each found a new bypass, now fixed. ", 8) + "This runs: codeforge gate reset"
	ask := `{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{"question":"` + q[:400] + `… (+90 chars)","options":[{"label":"Reset the gate","value":"codeforge gate reset"}]}}` + "\n" +
		`{"k":"tool-end","toolCallId":"q","output":{"type":"text","value":"User selected: codeforge gate reset"}}` + "\n"
	var stderr strings.Builder
	require.Equal(t, 0, runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, "codeforge gate reset", ask)), &stderr), stderr.String())
	stderr.Reset()
	require.Equal(t, hookExitBlock, runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, "codeforge gate reset", "")), &stderr))
	require.Contains(t, stderr.String(), "their pick is the approval", "a refusal says how to ask")
}

func TestHook_TheExpertFailsClosed(t *testing.T) {
	t.Setenv("CODEFORGE_GUARD", "")
	t.Setenv(modeEnv, modeWork)
	t.Setenv(modeJudgeEnv, "")
	raw, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "dispatch", "cwd": t.TempDir(),
		"transcript_path": filepath.Join(t.TempDir(), "missing.jsonl"), "tool_input": map[string]string{"agent": "codeforge-expert"}})
	require.NoError(t, err)
	for _, headless := range []string{"", "1"} {
		t.Setenv(noAskEnv, headless)
		var stderr strings.Builder
		require.Equal(t, hookExitBlock, runHook(t.Context(), t.TempDir(), strings.NewReader(string(raw)), &stderr), "headless=%q", headless)
		require.Contains(t, stderr.String(), "expert model costs more")
	}
}

func TestHook_ACommitWaitsForTheWalkthrough(t *testing.T) {
	for _, tc := range []struct {
		name, mode, command, log string
		headless, blocked        bool
	}{
		{"work mode, nothing asked", modeWork, "git commit -m x", logEdited, false, true},
		{"ticket mode, the user picked commit", modeTicket, "git commit -m x", logAnswered, false, false},
		{"commit only does not push", modeChat, "git push", logAnswered, false, true},
		{"the first, headless turn never commits", modeWork, "git commit -m x", logAnswered, true, true},
		{"other commands run", modeWork, "go test ./...", logEdited, false, false},
		{"a PR waits for its own answer", modeTicket, "gh pr create --draft", logAnswered, false, true},
		{"respond's first pass commits its fixes", "respond-first", "git commit -m fix", logEdited, true, false},
		{"respond's first pass never pushes", "respond-first", "git push", logEdited, true, true},
		{"respond's first pass makes no merges", "respond-first", "git merge --no-edit side", logEdited, true, true},
		{"one post answer posts one reply", modeWork, "gh pr comment 7 -b a && gh pr comment 8 -b b", logEdited + `{"k":"tool-start","toolCallId":"p","name":"ask_user","args":{}}` + "\n" + `{"k":"tool-end","toolCallId":"p","output":{"value":"User selected: post"}}` + "\n", false, true},
		{"respond mode is not gated", "respond", "git commit -m x", logEdited, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CODEFORGE_GUARD", "")
			t.Setenv(respondEnv, "")
			if tc.mode == "respond-first" {
				tc.mode = modeTicket
				t.Setenv(respondEnv, "1")
			}
			t.Setenv(modeEnv, tc.mode)
			t.Setenv(noAskEnv, "")
			if tc.headless {
				t.Setenv(noAskEnv, "1")
			}
			var stderr strings.Builder
			code := runHook(t.Context(), t.TempDir(), strings.NewReader(commitCall(t, tc.command, tc.log)), &stderr)
			if !tc.blocked {
				require.Equal(t, 0, code, stderr.String())
				return
			}
			require.Equal(t, hookExitBlock, code)
			if !tc.headless {
				require.Contains(t, stderr.String(), walkthroughQ, "the refusal says how to ask")
			}
		})
	}
}
