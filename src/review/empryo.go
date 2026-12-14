package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/codeliter/codeforge/src/effort"
)

var errEmpryoRun = errors.New("review: empryo run failed")

const maxStderrShown = 300

// EmpryoReviewer runs one read-only headless Empryo juror on a fixed model, sized by the triage tier.
type EmpryoReviewer struct {
	Bin   string
	Model string
	Dir   string
	Tier  Tier
	// Wrap runs the juror inside an OS sandbox that keeps the repository read-only.
	Wrap func(ctx context.Context, dir string, argv []string) *exec.Cmd
	// Sink, when set, receives the call's usage.
	Sink func(effort.Usage)
}

func (r EmpryoReviewer) Name() string {
	return r.Model
}

func (r EmpryoReviewer) Review(ctx context.Context, brief string) (string, error) {
	return r.run(ctx, brief+verdictRules(), verdictSchemaFile(), func(out string) bool { _, err := ParseVerdict(out); return err == nil })
}

// Ask runs the same read-only juror on a prompt that wants no verdict, such as writing a test, and returns its answer.
func (r EmpryoReviewer) Ask(ctx context.Context, prompt string) (string, error) {
	return r.run(ctx, prompt, "", func(out string) bool { return strings.TrimSpace(out) != "" })
}

// run runs the juror on prompt. complete says whether an answer is whole, so a run that hit its step limit after
// writing one is still an answer. schema, when set, is a JSON Schema file the answer must match.
func (r EmpryoReviewer) run(ctx context.Context, prompt, schema string, complete func(string) bool) (string, error) {
	// The panel runs to the longest model's limit; a model without a limit of its own stops at the usual one.
	if l := LimitFor(r.Model); l < AgentLimit {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l)
		defer cancel()
	}
	args := []string{
		"--headless", "--json", "--profile", "codeforge-gate", "--mode", "plan",
		"--model", r.Model, "--effort", fitEffort(r.Tier.Effort, supportedEfforts(ctx, r.Bin, r.Model)), "--cwd", r.Dir,
		"--max-steps", strconv.Itoa(r.Tier.MaxSteps), "--marionette-mode", "none",
	}
	if !r.Tier.Genome {
		args = append(args, "--no-genome")
	}
	if schema != "" {
		args = append(args, "--response-schema", schema)
	}
	// A juror stops itself a little before the hard kill, so a slow one still hands back the text it has.
	if d, ok := ctx.Deadline(); ok {
		args = append(args, "--timeout", strconv.FormatInt(max(time.Until(d)-KillGrace, time.Second).Milliseconds(), 10))
	}
	prompt += stepBudget(r.Tier.MaxSteps)
	if d, ok := ctx.Deadline(); ok {
		prompt += "\n\n" + TimeNote(max(time.Until(d)-KillGrace, time.Second))
	}
	argv := append([]string{r.Bin}, append(args, prompt)...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if r.Wrap != nil {
		cmd = r.Wrap(ctx, r.Dir, argv)
	}
	Bound(cmd)
	// CODEFORGE_LAUNCH=0: a juror inherits the marker when the gate runs inside a codeforge session, and must not
	// print a resume hint for its throwaway session.
	cmd.Env = append(cmd.Environ(), "CODEFORGE_GUARD=review", "EMPRYO_HOOK_ENV=CODEFORGE_*", "CODEFORGE_LAUNCH=0")

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()
	Reap(cmd)

	// Empryo exits non-zero when a run hits its step limit but still prints the JSON result,
	// often with a complete verdict, so the result is read before the exit code is judged.
	var res effort.EmpryoResult
	if err := json.Unmarshal(out, &res); err != nil {
		if runErr != nil {
			msg := stderr.String()
			if len(msg) > maxStderrShown {
				msg = msg[len(msg)-maxStderrShown:]
			}
			return "", fmt.Errorf("%w: %s: %w: %s", errEmpryoRun, r.Model, runErr, strings.TrimSpace(msg))
		}
		return "", fmt.Errorf("decoding %s result: %w", r.Model, err)
	}
	if r.Sink != nil {
		r.Sink(effort.UsageOf(r.Model, res))
	}
	// The engine's structured answer is the verdict itself, already checked against the schema: it is handed on as
	// the fenced block the rest of the gate reads.
	if len(res.Structured) > 0 && string(res.Structured) != "null" {
		res.Output = "```json\n" + string(res.Structured) + "\n```"
	}
	if complete(res.Output) {
		return res.Output, nil
	}
	if res.Error != "" {
		return res.Output, fmt.Errorf("%w: %s: %s", errEmpryoRun, r.Model, res.Error)
	}
	if runErr != nil {
		return res.Output, fmt.Errorf("%w: %s: %w", errEmpryoRun, r.Model, runErr)
	}
	return res.Output, nil
}
