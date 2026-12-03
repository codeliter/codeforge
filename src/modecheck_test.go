package src

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/forms"
)

func TestCheckMode_AsksBeforeTheHeadlessFirstReply(t *testing.T) {
	cfg := config.Config{Judges: []string{"x/judge"}}
	for _, tc := range []struct {
		name, cmd, reads, pick, want string
		args                         []string
		terminal, asked              bool
	}{
		{"a ticket typed in chat, switched", modeChat, modeTicket, modeTicket, modeTicket, []string{"can you implement this ticket ENG-412?"}, true, true},
		{"a ticket typed in chat, kept", modeChat, modeTicket, modeChat, modeChat, []string{"can you implement this ticket ENG-412?"}, true, true},
		{"the task fits the mode", modeWork, modeWork, "", modeWork, []string{"add a flag"}, true, false},
		{"the judge cannot say", modeWork, "", "", modeWork, []string{"add a flag"}, true, false},
		{"no task", modeChat, modeTicket, "", modeChat, nil, true, false},
		{"nobody at the terminal", modeChat, modeTicket, "", modeChat, []string{"implement ENG-1"}, false, false},
		{"--ticket already said it", modeTicket, modeChat, "", modeTicket, []string{"--ticket", "ENG-1", "why?"}, true, false},
		{"review is never checked", modeReview, modeChat, "", modeReview, []string{"42"}, true, false},
		{"a small change stays in work", modeWork, modeChat, "", modeWork, []string{"fix this typo"}, true, false},
		{"a review asked for in ticket mode stays", modeTicket, modeReview, "", modeTicket, []string{"review my local work"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldClassify, oldChoose, oldTerm := classifyMode, chooseMode, modeCheckTerminal
			t.Cleanup(func() { classifyMode, chooseMode, modeCheckTerminal = oldClassify, oldChoose, oldTerm })
			modeCheckTerminal = func() bool { return tc.terminal }
			classifyMode = func(context.Context, string, string, string) string { return tc.reads }
			asked := false
			chooseMode = func(title, _ string, options []forms.Option, _ string) (string, error) {
				asked = true
				require.Contains(t, title, "Start in "+tc.reads+" mode instead?")
				require.Len(t, options, 2)
				return tc.pick, nil
			}
			require.Equal(t, tc.want, checkMode(t.Context(), "empryo", cfg, tc.cmd, tc.args))
			require.Equal(t, tc.asked, asked)
		})
	}
}
