package src

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/codeliter/codeforge/src/review"
)

func TestShowGateResult(t *testing.T) {
	at := time.Date(2026, 12, 14, 13, 5, 0, 0, time.UTC)
	tests := []struct {
		name     string
		passed   bool
		blocking int
		err      error
		chip     string
		tone     string
	}{
		{"a pass", true, 0, nil, "gate ✓ pass · 13:05", "ok"},
		{"blocking findings", false, 3, nil, "gate ✗ 3 blocking · 13:05", "error"},
		{"no verdict", false, 0, review.ErrNoQuorum, "gate ? incomplete · 13:05", "warn"},
		{"a pass whose tests did not finish", true, 0, review.ErrTestsUnfinished, "gate ? incomplete · 13:05", "warn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := t.TempDir()
			require.NoError(t, showGateResult(repo, tt.passed, tt.blocking, tt.err, at))
			raw, err := os.ReadFile(filepath.Join(repo, gateChipRel))
			require.NoError(t, err)
			var morph struct {
				ID   string `json:"id"`
				When struct {
					Env []string `json:"env"`
				} `json:"when"`
				Chrome struct {
					Project struct {
						Chip string `json:"chip"`
						Tone string `json:"tone"`
					} `json:"project"`
				} `json:"chrome"`
			}
			require.NoError(t, json.Unmarshal(raw, &morph))
			require.Equal(t, "codeforge-gate", morph.ID)
			require.Equal(t, []string{launchMarker}, morph.When.Env, "only sessions codeforge starts show it")
			require.Equal(t, tt.chip, morph.Chrome.Project.Chip)
			require.Equal(t, tt.tone, morph.Chrome.Project.Tone)
			require.Contains(t, []string{"neutral", "ok", "warn", "error", "accent"}, morph.Chrome.Project.Tone, "a tone Empryo accepts")
		})
	}
}

func TestShowGateResult_NeverWritesThroughASymlink(t *testing.T) {
	repo, elsewhere := t.TempDir(), t.TempDir()
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(repo, ".empryo")))
	require.NoError(t, showGateResult(repo, true, 0, nil, time.Now()), "the link is replaced by a real folder, never followed")
	_, err := os.Stat(filepath.Join(elsewhere, "morphs", "codeforge-gate.json"))
	require.ErrorIs(t, err, os.ErrNotExist)
}
