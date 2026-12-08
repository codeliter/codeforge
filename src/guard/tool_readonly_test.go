package guard

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckTool_ReadOnlyRefusesTheEditorAndWorktreeChanges(t *testing.T) {
	call := func(tool string, args map[string]any) Input {
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		return Input{Tool: tool, Args: raw}
	}
	nested := func(name string, args map[string]any) Input {
		return call("run_tool", map[string]any{"name": name, "args": args})
	}
	for name, in := range map[string]Input{
		"editor":                   call("editor", map[string]any{"path": "a.go"}),
		"editor via run_tool":      nested("editor", map[string]any{"path": "a.go"}),
		"worktree create":          call("worktree", map[string]any{"action": "create", "branch": "x"}),
		"worktree move":            nested("worktree", map[string]any{"action": "move", "branch": "x"}),
		"worktree no action":       call("worktree", map[string]any{}),
		"worktree no arguments":    nested("worktree", nil),
		"an edit through run_tool": nested("edit_file", map[string]any{"path": ".empryo/sessions/s/session.jsonl"}),
	} {
		require.NotEmpty(t, CheckTool(in, true).Blocked, name)
		require.Empty(t, CheckTool(in, false).Blocked, name+": outside review mode it is allowed")
	}
	require.Empty(t, CheckTool(call("worktree", map[string]any{"action": "list"}), true).Blocked, "listing reads")
	require.Empty(t, CheckTool(nested("task_list", map[string]any{"action": "add", "title": "x"}), true).Blocked, "the task list is the session's own")
}

func TestCheckScript_ReadOnlyRefusesTheEditorAndWorktree(t *testing.T) {
	for _, code := range []string{
		"await api.tool('worktree', {action:'open', branch:'x', task:'edit'})",
		"await api.tool('editor', {path:'a.go'})",
	} {
		require.NotEmpty(t, checkScript(code, true).Blocked, code)
		require.Empty(t, checkScript(code, false).Blocked, code+": allowed outside review mode")
	}
	// run_tool can name a tool built at run time, so a script may never call it, in any mode.
	for _, code := range []string{
		"await api.tool('run_tool', {name:'worktree', args:{action:'create'}})",
		"await api.tool('run_tool', {name:'ed'+'itor', args:{path:'a.go'}})",
		"await api.tool('run_tool', {name:'shell', args:{command:'git push'}})",
	} {
		require.NotEmpty(t, checkScript(code, true).Blocked, code)
		require.NotEmpty(t, checkScript(code, false).Blocked, code)
	}
	require.Empty(t, checkScript("await api.tool('task_list', {titles:['a']})", true).Blocked)
}

func TestCheck_TheAgentMaySaveAProviderKeyOnlyOutsideReview(t *testing.T) {
	require.Empty(t, Check("codeforge provider key deepseek", false).Blocked)
	require.NotEmpty(t, Check("codeforge provider key deepseek", true).Blocked, "review mode")
	for _, cmd := range []string{"codeforge provider key", "codeforge provider key deepseek sk-123", "codeforge provider key $P", "codeforge provider set deepseek"} {
		require.NotEmpty(t, Check(cmd, false).Blocked, cmd)
	}
}
