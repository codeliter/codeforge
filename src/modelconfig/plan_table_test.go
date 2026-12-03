package modelconfig

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/config"
)

func TestPrintModelPlan_IsAnAlignedTable(t *testing.T) {
	plan := config.ModelPlan{Routes: []config.ModelRoute{
		{Role: "model", Primary: "subscriptions/claude-opus-5-5", Fallbacks: []string{"copilot/claude-opus-5.5", "llmgateway/claude-opus-5-5"}, StandIns: map[string]bool{"llmgateway/claude-opus-5-5": true}},
		{Role: "review.second_opinion", Primary: "opencode-go/deepseek-v4-pro"},
	}}
	var b strings.Builder
	printModelPlan(&b, plan)
	require.Equal(t, ""+
		"ROLE                   PRIMARY MODEL                  BACKUP\n"+
		"─────────────────────  ─────────────────────────────  "+strings.Repeat("─", 62)+"\n"+
		"model                  subscriptions/claude-opus-5-5  copilot/claude-opus-5.5 > llmgateway/claude-opus-5-5 (closest)\n"+
		"review.second_opinion  opencode-go/deepseek-v4-pro    native Empryo policy\n", b.String())
	require.NotContains(t, b.String(), "\t", "no raw tabs, which a terminal lines up at its own stops")
}
