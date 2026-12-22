package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/codeliter/codeforge/assets"
)

// Stability is what TestEvalLargeStability last measured, kept in testdata/stability.json: how steady the gate is with
// the prompts of Fingerprint. A release checks that they are still the ones it ships (see TestStabilityIsMeasured).
type Stability struct {
	Fingerprint string   `json:"fingerprint"`
	Models      []string `json:"models"`
	Cases       int      `json:"cases"`
	Runs        int      `json:"runs"`
	// Recall is the share of seeded bugs found, Agreement the share of run pairs that agree on each, Overlap how far
	// the runs' blocking findings overlap, and Late the share of run pairs where the second would block on something new.
	Recall    float64 `json:"recall"`
	Agreement float64 `json:"agreement"`
	Overlap   float64 `json:"overlap"`
	Late      float64 `json:"late"`
}

// ErrLessSteady is a measurement worse than the one on record by more than chance explains.
var ErrLessSteady = errors.New("review: the gate is less steady than the last measurement")

// How far a measurement may fall behind the one on record. A run of a few cases moves by a few points on its own.
const (
	recallSlack    = 0.05
	agreementSlack = 0.05
	overlapSlack   = 0.10
	lateSlack      = 0.10
)

// Fingerprint identifies everything the gate tells its models that is the same for every change: the gate reviewer's
// instructions, the rubric of the judges, the rules for the verdict and the notes of settling, proving and follow-ups.
func Fingerprint() string {
	sample := Local{Branch: "b", Base: "main", Stat: "a.go | 1 +", Diff: "diff --git a/a.go b/a.go\n+x := 1\n", Files: []string{"a.go"}}
	finding := []Finding{{File: "a.go", Line: 1, What: "x"}}
	return CacheKey(assets.Gate, assets.ReviewRubric, verdictRules(), stepBudget(maxTimedSteps), retryNote, confirmNote, proveNote,
		PromptLocal(sample, TierRisky.Panel(), nil), DeltaNote(Round{Blocking: finding}, sample.Files), OpenNote(finding))
}

// Compare says whether s is no worse than was, the measurement on record. Other models or cases are not comparable.
func (s Stability) Compare(was Stability) error {
	if fmt.Sprint(s.Models, s.Cases) != fmt.Sprint(was.Models, was.Cases) {
		return nil
	}
	worse := func(name string, now, before, slack float64) error {
		if now < before-slack {
			return fmt.Errorf("%w: %s %.2f, was %.2f", ErrLessSteady, name, now, before)
		}
		return nil
	}
	return errors.Join(worse("recall", s.Recall, was.Recall, recallSlack), worse("agreement", s.Agreement, was.Agreement, agreementSlack),
		worse("finding overlap", s.Overlap, was.Overlap, overlapSlack), worse("steady second rounds", 1-s.Late, 1-was.Late, lateSlack))
}

// LoadStability reads the measurement at path.
func LoadStability(path string) (Stability, error) {
	var s Stability
	raw, err := os.ReadFile(path)
	if err != nil {
		return s, fmt.Errorf("reading the stability measurement: %w", err)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("reading %s: %w", path, err)
	}
	return s, nil
}
