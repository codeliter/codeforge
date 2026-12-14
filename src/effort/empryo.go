//nolint:tagliatelle // Usage keys are read by scripts/gate-cost.sh; result keys are the engine's.
package effort

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/codeliter/codeforge/src/text"
)

// DefaultJudges pairs two model families so one family's blind spots do not decide alone.
var DefaultJudges = []string{"copilot/claude-haiku-5.5", "copilot/gpt-6-luna"}

const maxStderrBytes = 200

var errEmpryo = errors.New("empryo run failed")

// Usage is what one headless Empryo call spent, as the engine reports it.
// The JSON keys keep the field names, which scripts/gate-cost.sh reads from usage lines.
type Usage struct {
	Model      string        `json:"Model"`
	Input      int           `json:"Input"`
	Output     int           `json:"Output"`
	CacheRead  int           `json:"CacheRead"`
	CacheWrite int           `json:"CacheWrite"`
	Steps      int           `json:"Steps"`
	Cost       float64       `json:"Cost"`
	Duration   time.Duration `json:"Duration"`
	// Reasoning is the thinking tokens the engine reports (Empryo 4 and later); providers bill them as output.
	Reasoning int `json:"Reasoning,omitempty"`
	// Resolved is the provider/model that actually answered, when the engine says (Empryo 4 and later).
	Resolved string `json:"Resolved,omitempty"`
}

// UsageOf reads the usage block of an Empryo --json result.
func UsageOf(model string, res EmpryoResult) Usage {
	return Usage{
		Model: model, Input: res.Tokens.Input, Output: res.Tokens.Output,
		CacheRead: res.Tokens.CacheRead, CacheWrite: res.Tokens.CacheWrite,
		Steps: res.Steps, Cost: res.Cost, Duration: time.Duration(res.DurationMS) * time.Millisecond,
		Reasoning: res.Tokens.Reasoning, Resolved: res.Resolved(),
	}
}

// Resolved is the provider/model that answered, or "" when the engine did not report it.
func (res EmpryoResult) Resolved() string {
	if res.ResolvedModel == nil || res.ResolvedModel.ID == "" {
		return ""
	}
	if res.ResolvedModel.Provider == "" {
		return res.ResolvedModel.ID
	}
	return res.ResolvedModel.Provider + "/" + res.ResolvedModel.ID
}

// EmpryoResult is the part of Empryo's --json output codeforge reads.
type EmpryoResult struct {
	Output string  `json:"output"`
	Error  string  `json:"error"`
	Steps  int     `json:"steps"`
	Cost   float64 `json:"cost"`
	// DurationMS is the engine's wall time for the call.
	DurationMS int64 `json:"duration"`
	Tokens     struct {
		Input      int `json:"input"`
		Output     int `json:"output"`
		CacheRead  int `json:"cacheRead"`
		CacheWrite int `json:"cacheWrite"`
		Reasoning  int `json:"reasoning"`
	} `json:"tokens"`
	// ResolvedModel names the model that really answered (Empryo 4 and later); nil on older engines.
	ResolvedModel *struct {
		Provider string `json:"provider"`
		ID       string `json:"id"`
	} `json:"resolvedModel"`
	// Structured is the answer as JSON matching --response-schema, when one was given and the engine produced it.
	Structured json.RawMessage `json:"structured"`
}

// EmpryoJudge runs a single headless Empryo turn with no profile, repo map or tools context.
type EmpryoJudge struct {
	Bin   string
	Model string
	// Sink, when set, receives the call's usage.
	Sink func(Usage)
	// Steps is the step budget; zero means one. A judge that answers through a final tool call spends its only step
	// on it and exits with "Max steps reached", so callers that cannot afford to lose a vote give it two.
	Steps int
}

func (j EmpryoJudge) Ask(ctx context.Context, system, user string) (string, error) {
	cmd := exec.CommandContext(ctx, j.Bin,
		"--headless", "--json", "--no-profile", "--no-genome",
		"--model", j.Model, "--effort", "low", "--max-steps", "1",
		"--system", system, user)
	Bound(cmd)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()
	Reap(cmd)

	var res EmpryoResult
	if err := json.Unmarshal(out, &res); err != nil {
		if runErr != nil {
			return "", fmt.Errorf("running empryo: %w: %s", runErr, text.Shorten(stderr.String(), maxStderrBytes))
		}
		return "", fmt.Errorf("decoding empryo result: %w", err)
	}
	if j.Sink != nil {
		j.Sink(UsageOf(j.Model, res))
	}
	// Some models answer through a final tool call, which uses the single step and makes Empryo exit with
	// "Max steps reached" even though the answer is complete. A usable answer counts; only no answer is an error.
	if res.Output != "" {
		return res.Output, nil
	}
	if res.Error != "" {
		return "", fmt.Errorf("%w: %s", errEmpryo, res.Error)
	}
	if runErr != nil {
		return "", fmt.Errorf("running empryo: %w: %s", runErr, text.Shorten(stderr.String(), maxStderrBytes))
	}
	return "", fmt.Errorf("%w: empty answer", errEmpryo)
}
