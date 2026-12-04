package review

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSetAgentLimit_TheWholeClockGrowsWithIt(t *testing.T) {
	agent, hard := AgentLimit, HardLimit
	t.Cleanup(func() { AgentLimit, HardLimit = agent, hard })
	SetAgentLimit(4*time.Minute + 30*time.Second)
	require.Equal(t, 270*time.Second, AgentLimit)
	require.Equal(t, 360*time.Second, HardLimit)
	SetAgentLimit(0)
	require.Equal(t, DefaultAgentLimit, AgentLimit)
	require.Equal(t, 270*time.Second, HardLimit, "the default review clock is unchanged")
}
