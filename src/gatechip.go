package src

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// gateChipRel is where the gate leaves its result for Empryo: a project morph, which Empryo reads from .empryo/morphs
// and redraws a moment after the file changes. It adds one chip to the status bar of the sessions codeforge starts
// (the CODEFORGE_LAUNCH variable wakes it), so the last gate result sits next to the Codeforge chip. .empryo is kept
// out of git by Empryo, and the morph is UI only, so it needs no approval.
const gateChipRel = ".empryo/morphs/codeforge-gate.json"

// morphRuntime is the Empryo morph format the chip is written in (Empryo 4).
const morphRuntime = 3

// gateChipText says what the last gate run found, in a few words, and the tone Empryo draws it in: one of the tones
// Empryo 4 accepts (neutral, ok, warn, error, accent), since an unknown one is dropped.
func gateChipText(passed bool, blocking int, runErr error, at time.Time) (text, tone string) {
	when := at.Format("15:04")
	switch {
	case runErr != nil:
		return "gate ? incomplete · " + when, "warn"
	case passed:
		return "gate ✓ pass · " + when, "ok"
	default:
		return fmt.Sprintf("gate ✗ %d blocking · %s", blocking, when), "error"
	}
}

// showGateResult writes the gate chip for repo. A failure only loses the chip, never the gate's result.
func showGateResult(repo string, passed bool, blocking int, runErr error, at time.Time) error {
	text, tone := gateChipText(passed, blocking, runErr, at)
	morph := map[string]any{
		"schemaVersion": morphRuntime, "runtime": morphRuntime, "minRuntime": morphRuntime, "version": "1.0.0",
		"id": "codeforge-gate", "name": "Codeforge gate",
		"description":  "The last codeforge gate run on this checkout. codeforge rewrites this file after every run.",
		"fallbackText": text,
		"when":         map[string]any{"env": []string{launchMarker}},
		"chrome":       map[string]any{"project": map[string]any{"chip": text, "tone": tone}},
	}
	data, err := json.MarshalIndent(morph, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the gate chip: %w", err)
	}
	if have, err := os.ReadFile(filepath.Join(repo, gateChipRel)); err == nil && string(have) == string(data) {
		return nil
	}
	return writeFile(repo, gateChipRel, data, privateFile)
}
