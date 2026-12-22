package guard

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReadSessionFacts_UnwalkedAreTheEditsSinceTheAnswer(t *testing.T) {
	line := func(id, name, args, out string) string {
		return `{"k":"tool-start","ts":1000,"toolCallId":"` + id + `","name":"` + name + `","args":` + args + "}\n" +
			`{"k":"tool-end","ts":3000,"toolCallId":"` + id + `","output":{"type":"text","value":"` + out + `"}}` + "\n"
	}
	path := filepath.Join(t.TempDir(), "log.jsonl")
	log := line("a", "edit_file", `{"path":"a.go"}`, "ok") + line("q", "ask_user", `{}`, "User selected: wait") +
		line("b", "run_tool", `{"name":"edit_file","args":{"path":"b.go"}}`, "ok") + line("c", "shell", `{"command":"touch x"}`, "") +
		line("o", "ask_user", `{}`, "User selected: here")
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	facts, ok := ReadSessionFacts(path)
	require.True(t, ok)
	from, to := time.UnixMilli(1000), time.UnixMilli(3000)
	require.Equal(t, []FileEdit{{Path: "b.go", From: from, To: to}, {From: from, To: to}}, facts.Unwalked)
}
