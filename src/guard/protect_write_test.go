package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProtectedWrite(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	call := func(tool string, args map[string]any, paths ...string) Input {
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		return Input{Tool: tool, Cwd: "/repo", Args: raw, Paths: paths}
	}
	log := "/repo/.empryo/sessions/abc/session.jsonl"
	for name, tc := range map[string]struct {
		in         Input
		protected  bool
		transcript bool
	}{
		"an edit to the session log":               {call("edit_file", map[string]any{"path": log}, log), true, true},
		"an append to the session log":             {call("shell", map[string]any{"command": "echo x >> " + log}, log), true, true},
		"another session's log":                    {call("edit_file", map[string]any{"path": "/repo/.empryo/sessions/other/session.jsonl"}, ".empryo/sessions/other/session.jsonl"), true, true},
		"codeforge's config":                       {call("edit_file", map[string]any{"path": "~/.codeforge/config.yaml"}, "~/.codeforge/config.yaml"), true, false},
		"Empryo's hook settings":                   {call("shell", map[string]any{"command": "printf x > ~/.empryo/hooks.json"}, "~/.empryo/hooks.json"), true, false},
		"the project's hook settings":              {call("edit_file", map[string]any{"path": ".empryo/hooks.json"}, ".empryo/hooks.json"), true, false},
		"Empryo's config":                          {call("edit_file", map[string]any{"path": filepath.Join(home, ".empryo", "config.json")}, filepath.Join(home, ".empryo", "config.json")), true, false},
		"a log path built at run time":             {call("shell", map[string]any{"command": "echo x >> $(ls -t .empryo/sessions/*/session.jsonl | head -1)"}, "$(ls -t .empryo/sessions/*/session.jsonl | head -1)"), true, true},
		"a settings path in a variable":            {call("shell", map[string]any{"command": "f=~/.codeforge/config.yaml; echo x > $f"}, "$f"), true, false},
		"a commit message naming a protected file": {call("shell", map[string]any{"command": "git commit -m 'Explain hooks.json and .codeforge'"}), false, false},
		"a shell write through run_tool":           {call("run_tool", map[string]any{"name": "shell", "args": map[string]any{"command": "echo x >> .empryo/sessions/s/session.jsonl"}}), true, true},
		"a settings write through run_tool":        {call("run_tool", map[string]any{"name": "edit_file", "args": map[string]any{"path": "~/.codeforge/config.yaml"}}), true, false},
		"a script that edits the log":              {call("code_script", map[string]any{"code": "api.edit.file('.empryo/sessions/s/session.jsonl','a','b')"}), true, true},
		"a script that reads the log":              {call("code_script", map[string]any{"code": "return api.read('.empryo/sessions/s/session.jsonl')"}), false, false},
		"a script that edits with a spaced dot":    {call("code_script", map[string]any{"code": "api . edit.file('.empryo/sessions/s/session.jsonl','a','b')"}), true, true},
		"a script that edits across lines":         {call("code_script", map[string]any{"code": "api\n.edit.file('~/.codeforge/config.yaml','a','b')"}), true, false},
		"a script editing Claude's settings":       {call("code_script", map[string]any{"code": "api.edit.file('.claude/settings.json','a','b')"}), true, false},
		"run_tool editing Codex's config":          {call("run_tool", map[string]any{"name": "edit_file", "args": map[string]any{"path": ".codex/config.toml"}}), true, false},
		"python writing codeforge's config":        {call("shell", map[string]any{"command": "python3 -c \"open('/u/.codeforge/config.yaml','w')\""}), true, false},
		"a wrapped shell writing the log":          {call("shell", map[string]any{"command": "sh -c 'echo x > .empryo/sessions/s/session.jsonl'"}), true, true},
		"git in codeforge's folder":                {call("shell", map[string]any{"command": "git -C ~/.codeforge config a b"}), true, false},
		"reading the session log":                  {call("shell", map[string]any{"command": "grep ask_user " + log}, log), false, false},
		"reading codeforge's config":               {call("shell", map[string]any{"command": "cat ~/.codeforge/config.yaml"}, "~/.codeforge/config.yaml"), false, false},
		"the read tool":                            {call("read", map[string]any{"path": log}, log), false, false},
		"an ordinary file":                         {call("edit_file", map[string]any{"path": "src/a.go"}, "src/a.go"), false, false},
	} {
		reason, transcript := ProtectedWrite(tc.in)
		require.Equal(t, tc.protected, reason != "", name)
		require.Equal(t, tc.transcript, transcript, name)
	}
}
