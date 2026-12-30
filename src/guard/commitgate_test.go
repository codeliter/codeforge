package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func shellCall(t *testing.T, tool, command string) Input {
	t.Helper()
	args, err := json.Marshal(map[string]any{"command": command})
	require.NoError(t, err)
	return Input{Tool: tool, Args: args}
}

func TestGitWrites(t *testing.T) {
	for _, tc := range []struct {
		command      string
		commit, push bool
	}{
		{"git status", false, false},
		{"git commit -m 'Open the Map row'", true, false},
		{"git add -A && git commit -m x && git push", true, true},
		{"git -C sub push -u origin HEAD", false, true},
		{"/usr/bin/git commit --amend --no-edit", true, false},
		{"echo 'git push' > notes.txt", false, false},
		{"git log --grep commit", false, false},
		{"cd sub; git merge main", true, false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			commit, push := GitWrites(shellCall(t, "shell", tc.command))
			require.Equal(t, []bool{tc.commit, tc.push}, []bool{commit, push})
		})
	}
	args, err := json.Marshal(map[string]any{"action": "commit", "message": "x"})
	require.NoError(t, err)
	commit, _ := GitWrites(Input{Tool: "git", Args: args})
	require.True(t, commit, "Empryo's git tool counts too")
	nested, err := json.Marshal(map[string]any{"name": "shell", "args": map[string]any{"command": "git push"}})
	require.NoError(t, err)
	_, push := GitWrites(Input{Tool: "run_tool", Args: nested})
	require.True(t, push, "and a shell run through run_tool")
}

func TestDispatchesExpertAndEdits(t *testing.T) {
	call := func(tool string, args any) Input {
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		return Input{Tool: tool, Args: raw}
	}
	require.True(t, DispatchesExpert(call("dispatch", map[string]any{"tasks": []any{map[string]any{"agent": "codeforge-expert", "task": "x"}}})))
	require.True(t, DispatchesExpert(call("run_tool", map[string]any{"name": "background_dispatch", "args": map[string]any{"agent": "codeforge-expert"}})))
	require.True(t, DispatchesExpert(call("code_script", map[string]any{"code": "await api.tool('dispatch',{tasks:[{agent:'codeforge-expert',task:'x'}]})"})))
	require.False(t, DispatchesExpert(call("dispatch", map[string]any{"agent": "codeforge-work", "task": "summarize codeforge-expert.md"})), "a task that only mentions it")
	require.True(t, Edits(call("code_script", map[string]any{"code": "api.edit.create('a.go','x')"})))
	require.True(t, Edits(call("run_tool", map[string]any{"name": "code_script", "args": map[string]any{"code": "await api.edit.symbol(p,n,t)"}})))
	require.False(t, Edits(call("code_script", map[string]any{"code": "return api.read('a.go')"})))
}

func TestScriptsAskFirstWhateverTheSpelling(t *testing.T) {
	script := func(code string) Input {
		raw, err := json.Marshal(map[string]any{"code": code})
		require.NoError(t, err)
		return Input{Tool: "code_script", Args: raw}
	}
	for _, code := range []string{
		"api . edit . create('a.go','x')", "api?.edit.create('a.go','x')", "api['edit'].create('a.go','x')",
		"const e = api.edit; e.create('a','b')", "return `${api.edit.create('a.go','x')}`", "await api.tool('edit_file',{path:'a'})",
	} {
		require.True(t, Edits(script(code)), code)
	}
	require.False(t, Edits(script("return api.read('a.go')")))
	for _, code := range []string{
		"api.tool('dispatch',{agent:'codeforge-expert'})", "const a='codeforge-expert'; await api.tool('dispatch',{agent:a})",
		"return `${api.tool('dispatch',{agent:'codeforge-expert'})}`", "api.tool('profiles',{action:'select',name:'codeforge-expert'})",
	} {
		require.Equal(t, 1, ExpertHandOffs(script(code)), code)
	}
	require.Equal(t, 2, ExpertHandOffs(script("api.tool('dispatch',{tasks:[{agent:'codeforge-expert'},{agent:'codeforge-expert'}]})")), "a fan-out counts each")
	require.Equal(t, 0, ExpertHandOffs(script("api.tool('dispatch',{agent:'codeforge-work'})")))
}

func TestExpertHandOffs_ProfilesAndFanOut(t *testing.T) {
	call := func(tool string, args any) Input {
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		return Input{Tool: tool, Args: raw}
	}
	require.Equal(t, 1, ExpertHandOffs(call("profiles", map[string]any{"action": "select", "name": "codeforge-expert"})))
	require.Equal(t, 1, ExpertHandOffs(call("run_tool", map[string]any{"name": "profiles", "args": map[string]any{"action": "select", "name": "codeforge-expert"}})))
	require.Equal(t, 0, ExpertHandOffs(call("profiles", map[string]any{"action": "get", "name": "codeforge-expert"})))
	require.Equal(t, 2, ExpertHandOffs(call("dispatch", map[string]any{"tasks": []any{map[string]any{"agent": "codeforge-expert"}, map[string]any{"agent": "codeforge-expert"}}})))
}

func TestSessionFacts_ParallelCallsShareNoAnswer(t *testing.T) {
	post := `{"k":"tool-start","toolCallId":"%s","name":"shell","args":{"command":"gh pr comment 7 -b x"}}` + "\n"
	path := transcript(t, "ask:post")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	data = append(data, []byte(strings.ReplaceAll(post, "%s", "p1")+strings.ReplaceAll(post, "%s", "p2"))...)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	current := shellCall(t, "shell", "gh pr comment 7 -b x")
	current.Args = json.RawMessage(`{"command":"gh pr comment 7 -b x"}`)
	facts, ok := ReadSessionFacts(path, current)
	require.True(t, ok)
	require.False(t, PostAllowed(facts.Answers), "the other post running beside it used the answer up")

	// A finished script that both edits and hands off uses up the grant.
	both := `{"k":"tool-start","toolCallId":"s","name":"code_script","args":{"code":"api.edit.create('a','b'); await api.tool('dispatch',{agent:'codeforge-expert'})"}}` + "\n" +
		`{"k":"tool-end","toolCallId":"s","output":{"value":"ok"}}` + "\n"
	path = transcript(t, "ask:expert")
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(data, []byte(both)...), 0o600))
	facts, _ = ReadSessionFacts(path)
	require.False(t, facts.ExpertGranted)
	require.True(t, facts.Edited)
}

func TestSessionFacts_AnswersCountOnlyFromTheirQuestion(t *testing.T) {
	q := func(id, labels, answer string) string {
		return `{"k":"tool-start","toolCallId":"` + id + `","name":"ask_user","args":{"options":[` + labels + `]}}` + "\n" +
			`{"k":"tool-end","toolCallId":"` + id + `","output":{"value":"User selected: ` + answer + `"}}` + "\n"
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(q("a", `{"label":"Go","value":"go"},{"label":"Wait","value":"wait"}`, "go")+
		q("b", `{"label":"Use the expert","value":"expert"}`, "expert")), 0o600))
	facts, ok := ReadSessionFacts(path)
	require.True(t, ok)
	require.Empty(t, facts.PlanAnswer, "go from another question is no plan answer")
	require.False(t, facts.ExpertGranted, "expert from another question grants nothing")

	// The call being decided is found whatever the order of its keys.
	edit := `{"k":"tool-start","toolCallId":"now","name":"edit_file","args":{"path":"a.go","oldString":"x"}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(edit), 0o600))
	facts, _ = ReadSessionFacts(path, Input{Tool: "edit_file", Args: json.RawMessage(`{"oldString":"x","path":"a.go"}`)})
	require.False(t, facts.Edited)

	// The hook names a dispatch Agent, the transcript dispatch: the call is still found by its arguments.
	grant := `{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{"options":[{"label":"Hand it over"}]}}` + "\n" +
		`{"k":"tool-end","toolCallId":"q","output":{"value":"User selected: expert"}}` + "\n" +
		`{"k":"tool-start","toolCallId":"d","name":"dispatch","args":{"tasks":[{"agent":"codeforge-expert","task":"x"}]}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(grant), 0o600))
	facts, _ = ReadSessionFacts(path, Input{Tool: "Agent", Args: json.RawMessage(`{"tasks":[{"task":"x","agent":"codeforge-expert"}]}`)})
	require.True(t, facts.ExpertGranted)
}

// Empryo 4's Mito can answer a lane's question for the owner. The engine words that answer differently from a pick
// ("Answer from Mito, on the owner's behalf. The owner has not confirmed it, ... Selected: push"), and it must never
// stand in for the user's own Commit and push.
func TestSessionFacts_AnAnswerOnTheOwnersBehalfIsNoPick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answers.jsonl")
	delegated := "Answer from Mito, on the owner's behalf. The owner has not confirmed it, so it approves nothing on your " +
		"ask-first list: no push, merge, deploy, post or message, no deleting work git cannot bring back or unmerged branches. Selected: push"
	answer, err := json.Marshal(delegated)
	require.NoError(t, err)
	log := `{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{"options":[{"label":"Commit and push","value":"push"}]}}` + "\n" +
		`{"k":"tool-end","toolCallId":"q","output":{"type":"text","value":` + string(answer) + `}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	answers, ok := answersSinceEdit(path)
	require.True(t, ok)
	commit, push := CommitAllowed(answers)
	require.False(t, commit)
	require.False(t, push)
	facts, _ := ReadSessionFacts(path)
	require.False(t, PostAllowed(facts.Answers))
	require.NotContains(t, facts.Answers, "push")
}

func TestSessionFacts_PlanAndExpert(t *testing.T) {
	facts, ok := ReadSessionFacts(transcript(t, "ask:go", "ask:stop"))
	require.True(t, ok)
	require.Equal(t, "stop", facts.PlanAnswer, "the latest plan answer decides")
	facts, _ = ReadSessionFacts(transcript(t, "ask:expert"))
	require.True(t, facts.ExpertGranted)
	_, ok = ReadSessionFacts("")
	require.False(t, ok)
}

func TestGate_BypassesFoundByTheReview(t *testing.T) {
	sh := func(c string) Input { return shellCall(t, "shell", c) }
	script := func(code string) Input {
		raw, err := json.Marshal(map[string]any{"code": code})
		require.NoError(t, err)
		return Input{Tool: "code_script", Args: raw}
	}
	// Scripts run commands too.
	require.True(t, OpensPR(script(`await api.run("gh pr create --draft")`)))
	require.True(t, PostsReply(script(`await api.tool("shell", {command: "gh pr comment 7 -b x"})`)))
	_, push := GitWrites(script(`await api.run("git push")`))
	require.True(t, push)
	// gh's other spellings and endpoints.
	require.True(t, PostsReply(sh("gh api repos/o/r/issues/7/comments --field=body=x")))
	require.True(t, PostsReply(sh("gh api repos/o/r/issues/7/comments --raw-field=body=x")))
	require.True(t, PostsReply(sh("gh api repos/o/r/issues/7/comments --input=payload.json")))
	require.True(t, PostsReply(sh("gh api graphql --input q.json")), "a query in a file may be a mutation")
	require.True(t, PostsReply(sh("gh api repos/o/r/pulls/7/reviews -f event=COMMENT -f body=x")))
	require.False(t, PostsReply(sh("gh api repos/o/r/pulls/7/comments/123/replies")), "a read")
	require.True(t, PostsReply(sh("gh api -X POST repos/o/r/pulls/7/comments/123/replies")))
	require.Equal(t, 2, Posts(sh("gh pr comment 7 -b one && gh pr comment 8 -b two")))
	// gh stack submit pushes; respond's exemption covers plain commits only.
	_, push = GitWrites(sh("gh stack submit"))
	require.True(t, push)
	require.True(t, OnlyCommits(sh("git add -A && git commit -m fix")))
	for _, c := range []string{"git merge --no-edit side", "git cherry-pick abc", "git revert abc", "git am x.patch"} {
		require.False(t, OnlyCommits(sh(c)), c)
	}
	// Shell writes are edits; verification is not.
	for _, c := range []string{"printf x > a.go", "sed -i '' s/a/b/ a.go", `python3 -c "open('a.go','w').write('x')"`, "gofmt -w src", "rm a.go"} {
		require.True(t, Edits(sh(c)), c)
	}
	for _, c := range []string{"go test ./...", "go vet ./src/", "gofmt -l src", "grep -n x a.go", "make test"} {
		require.False(t, Edits(sh(c)), c)
	}
}

func TestSessionFacts_ARefusedOrFailedCallDidNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	log := `{"k":"tool-start","toolCallId":"e","name":"edit_file","args":{"path":"a.go"}}` + "\n" +
		`{"k":"tool-end","toolCallId":"e","output":{"type":"error-text","value":"[Hook blocked] codeforge blocked this: plan first"}}` + "\n" +
		`{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{"options":[{"label":"Hand it over"}]}}` + "\n" +
		`{"k":"tool-end","toolCallId":"q","output":{"type":"text","value":"User selected: expert"}}` + "\n" +
		`{"k":"tool-start","toolCallId":"d","name":"dispatch","args":{"agent":"codeforge-expert"}}` + "\n" +
		`{"k":"tool-end","toolCallId":"d","output":{"type":"error-text","value":"provider error"}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	facts, ok := ReadSessionFacts(path)
	require.True(t, ok)
	require.False(t, facts.Edited, "a blocked edit is no first edit, so a retry still needs the plan")
	require.True(t, facts.ExpertGranted, "a hand-off that failed used up nothing")
}

func TestGateCommandApproved_OnlyThePickedCommandRuns(t *testing.T) {
	facts := SessionFacts{LastQuestion: "Accept a.go:12 as it is? This runs: codeforge gate accept a.go:12 the retry is bounded elsewhere", LastAnswer: "accept"}
	require.True(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate accept a.go:12 the retry is bounded elsewhere"), facts))
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate accept b.go:3 x"), facts), "another finding")
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate reset"), facts), "another command")
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate accept a.go:12 the retry is bounded elsewhere && rm x"), facts), "and something else")
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate accept a.go:12 the retry is bounded elsewhere"), SessionFacts{LastQuestion: facts.LastQuestion, LastAnswer: "keep"}), "the user kept it blocking")
	reset := SessionFacts{LastQuestion: "Reset the gate? This runs: codeforge gate reset", LastAnswer: "reset"}
	require.True(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate reset"), reset))
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate reset $X"), reset))
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate accept a.go:12 the"), facts), "a shorter command inside the one shown")
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate accept a.go:1"), facts))

	set := SessionFacts{LastQuestion: "Make Sonnet the reviewer? This runs: `codeforge models set review.model subscriptions/claude-sonnet-5-5`", LastAnswer: "codeforge models set review.model subscriptions/claude-sonnet-5-5"}
	require.True(t, GateCommandApproved(shellCall(t, "shell", "codeforge models set review.model subscriptions/claude-sonnet-5-5"), set))
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge models set model subscriptions/claude-sonnet-5-5"), set), "another role")
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge models set"), SessionFacts{LastQuestion: "This runs: codeforge models set", LastAnswer: "codeforge models set"}), "the picker needs a person")
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge models set review.model subscriptions/claude-sonnet-5-5"), SessionFacts{LastQuestion: set.LastQuestion, LastAnswer: "keep"}))
	require.True(t, GateCommandApproved(shellCall(t, "shell", "codeforge  models set review.model subscriptions/claude-sonnet-5-5"), SessionFacts{LastQuestion: set.LastQuestion, LastAnswer: " codeforge models  set review.model subscriptions/claude-sonnet-5-5 "}), "spacing is not the command")
	require.True(t, GateCommandApproved(shellCall(t, "shell", "codeforge models set review.model 'subscriptions/claude-sonnet-5-5'"), set), "quoting is not the command")
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge models set --global review.model subscriptions/claude-sonnet-5-5"), SessionFacts{LastQuestion: "This runs: `codeforge models set --global review.model subscriptions/claude-sonnet-5-5`", LastAnswer: "codeforge models set --global review.model subscriptions/claude-sonnet-5-5"}), "a flag")
	require.True(t, SetsModels(shellCall(t, "shell", "codeforge model set")), "the picker is a model change too")

	// One pick covers one run.
	path := filepath.Join(t.TempDir(), "session.jsonl")
	log := `{"k":"tool-start","toolCallId":"q","name":"ask_user","args":{"question":"Reset the gate? This runs: codeforge gate reset"}}` + "\n" +
		`{"k":"tool-end","toolCallId":"q","output":{"type":"text","value":"User selected: reset"}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	f, _ := ReadSessionFacts(path)
	require.True(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate reset"), f))
	log += `{"k":"tool-start","toolCallId":"r","name":"shell","args":{"command":"codeforge gate reset"}}` + "\n" +
		`{"k":"tool-end","toolCallId":"r","output":{"type":"text","value":"run count cleared"}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	f, _ = ReadSessionFacts(path)
	require.False(t, GateCommandApproved(shellCall(t, "shell", "codeforge gate reset"), f))
}

func TestGateCommandApproved_ThePickedValueIsTheCommand(t *testing.T) {
	long := strings.Repeat("Context the user reads first. ", 20) + "This runs: codeforge gate reset" // past Empryo's 400-character cut
	cut := long[:400] + "… (+" + "200 chars)"
	for name, tc := range map[string]struct {
		cmd, question, answer string
		ok                    bool
	}{
		"reset, value is the command, question cut":      {"codeforge gate reset", cut, "codeforge gate reset", true},
		"accept with a quoted reason":                    {"codeforge gate accept src/a.go:3 'not a bug'", "Accept it?", "codeforge gate accept src/a.go:3 not a bug", true},
		"the old form: value reset, command in question": {"codeforge gate reset", "This runs: `codeforge gate reset`", "reset", true},
		"the old form, command cut from the question":    {"codeforge gate reset", cut, "reset", false},
		"another command than the one picked":            {"codeforge gate reset", "", "codeforge gate accept a.go:1 x", false},
		"a learned rule the user accepts":                {"codeforge learn accept P1", "", "codeforge learn accept P1", true},
		"a learn command naming a session":               {"codeforge learn accept P1 --session s", "", "codeforge learn accept P1 --session s", false},
		"a PR finding the user accepts":                  {"codeforge review accept 5 src/a.go:3 by design", "", "codeforge review accept 5 src/a.go:3 by design", true},
		"gate unaccept":                                  {"codeforge gate unaccept src/a.go:3", "", "codeforge gate unaccept src/a.go:3", true},
		"a new command answered with a word":             {"codeforge gate unaccept src/a.go:3", "This runs: codeforge gate unaccept src/a.go:3", "cmd", false},
		"observe is never approved":                      {"codeforge observe", "", "codeforge observe", false},
		"a flag smuggled into a set":                     {"codeforge models set --global model a/b", "", "codeforge models set --global model a/b", false},
	} {
		got := GateCommandApproved(shellCall(t, "shell", tc.cmd), SessionFacts{LastQuestion: tc.question, LastAnswer: tc.answer})
		require.Equal(t, tc.ok, got, name)
	}
}

func TestUserPicked_OnlyWhatAPickCanApprove(t *testing.T) {
	require.True(t, UserPicked(shellCall(t, "shell", "codeforge gate reset")))
	require.True(t, UserPicked(shellCall(t, "shell", "codeforge learn forget R2")))
	require.False(t, UserPicked(shellCall(t, "shell", "codeforge gate reset $X")))
	require.False(t, UserPicked(shellCall(t, "shell", "codeforge gate reset && rm x")))
	require.False(t, UserPicked(shellCall(t, "shell", "codeforge observe")))
}

func TestOpensPR(t *testing.T) {
	for command, want := range map[string]bool{
		"gh pr create --draft --title x --body y": true,
		"git push -u origin HEAD && gh pr create": true,
		"gh stack submit":                         true,
		"gh pr view 3":                            false,
		"echo 'gh pr create'":                     false,
	} {
		require.Equal(t, want, OpensPR(shellCall(t, "shell", command)), command)
	}
	require.True(t, PRAllowed([]string{"push", "pr"}))
	require.False(t, PRAllowed([]string{"push"}), "pushing is not opening a PR")
}

// answersSinceEdit are the picks since the last call that could have changed files.
func answersSinceEdit(path string, current ...Input) ([]string, bool) {
	f, ok := ReadSessionFacts(path, current...)
	return f.Answers, ok
}

func TestPostsReply(t *testing.T) {
	for command, want := range map[string]bool{
		"gh api repos/o/r/pulls/7/comments/123/replies -f body='Fixed in abc.'":  true,
		"gh pr comment 7 --body 'Thanks'":                                        true,
		"gh api repos/o/r/pulls/7/comments --paginate":                           false,
		"gh api repos/o/r/issues/7/comments -f body=x":                           true,
		"gh pr view 7 --comments":                                                false,
		"gh pr review 7 --comment --body-file c.md":                              true,
		"gh api graphql -f query='mutation { addPullRequestReviewThreadReply }'": true,
		"gh api graphql -f query='query { viewer { login } }'":                   false,
	} {
		require.Equal(t, want, PostsReply(shellCall(t, "shell", command)), command)
	}
	require.True(t, PostAllowed([]string{"skip", "post"}))
	require.False(t, PostAllowed([]string{"post", "skip"}), "the latest answer decides")
	require.False(t, PostAllowed(nil))
}

// transcript writes an Empryo session log from tool calls: "edit", or "ask:ANSWER" for a question the user answered.
func transcript(t *testing.T, events ...string) string {
	t.Helper()
	var b strings.Builder
	for i, e := range events {
		id := "call" + string(rune('a'+i))
		switch {
		case e == "edit":
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"edit_file","args":{}}` + "\n" + `{"k":"tool-end","toolCallId":"` + id + `","output":{"value":"ok"}}` + "\n")
		case e == "ask-deferred:push":
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"run_tool","args":{"name":"ask_user","args":{}}}` + "\n")
			b.WriteString(`{"k":"tool-end","toolCallId":"` + id + `","output":{"type":"text","value":"User selected: push"}}` + "\n")
		case strings.HasPrefix(e, "ask:"):
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"ask_user","args":{"options":[{"label":"Go ahead"},{"label":"Hand it over"}]}}` + "\n")
			b.WriteString(`{"k":"tool-end","toolCallId":"` + id + `","output":{"type":"text","value":"User selected: ` + e[4:] + `"}}` + "\n")
		case e == "posted":
			b.WriteString(`{"k":"tool-start","toolCallId":"` + id + `","name":"shell","args":{"command":"gh pr comment 7 -b x"}}` + "\n" + `{"k":"tool-end","toolCallId":"` + id + `","output":{"value":"ok"}}` + "\n")
		case e == "user:commit":
			b.WriteString(`{"k":"user","ui":{"role":"user","content":"commit"}}` + "\n")
		}
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(b.String()), 0o600))
	return path
}

func TestCommitAllowed_OnlyAPickSinceTheLastEditCounts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		events       []string
		commit, push bool
	}{
		{"nothing asked", []string{"edit"}, false, false},
		{"commit typed in the chat is no answer", []string{"edit", "user:commit"}, false, false},
		{"commit only", []string{"edit", "ask:commit"}, true, false},
		{"commit and push", []string{"edit", "ask:push"}, true, true},
		{"not yet", []string{"edit", "ask:wait"}, false, false},
		{"opened in the IDE, then commit only", []string{"edit", "ask:open", "ask:commit"}, true, false},
		{"commit only, then push asked again", []string{"edit", "ask:commit", "ask:push"}, true, true},
		{"an edit after the answer needs a new one", []string{"edit", "ask:push", "edit"}, false, false},
		{"a question asked through run_tool", []string{"edit", "ask-deferred:push"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers, ok := answersSinceEdit(transcript(t, tc.events...))
			require.True(t, ok)
			commit, push := CommitAllowed(answers)
			require.Equal(t, []bool{tc.commit, tc.push}, []bool{commit, push})
		})
	}
	answers, ok := answersSinceEdit(transcript(t, "ask:post", "posted"))
	require.True(t, ok)
	require.False(t, PostAllowed(answers), "one answer posts one reply")
	answers, _ = answersSinceEdit(transcript(t, "ask:post", "posted", "ask:post"))
	require.True(t, PostAllowed(answers))
	_, ok = answersSinceEdit(filepath.Join(t.TempDir(), "missing.jsonl"))
	require.False(t, ok)
	// Empryo writes a call's start before the hook runs: the call being decided has not happened yet.
	path := transcript(t, "ask:post")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	data = append(data, []byte(`{"k":"tool-start","toolCallId":"now","name":"shell","args":{"command":"gh pr comment 7 -b x"}}`+"\n")...)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	current := Input{Tool: "shell", Args: json.RawMessage(`{"command":"gh pr comment 7 -b x"}`)}
	answers, ok = answersSinceEdit(path, current)
	require.True(t, ok)
	require.True(t, PostAllowed(answers), "the post being decided does not use up its own answer")
}
