package review

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestStabilityIsMeasured fails a release whose review prompts are not the ones last measured. It runs where a release
// is built (GitHub sets GITHUB_REF_TYPE=tag there) and with `make release-check`, never on an ordinary run: a prompt may
// change many times before it is worth measuring.
func TestStabilityIsMeasured(t *testing.T) {
	if os.Getenv("GITHUB_REF_TYPE") != "tag" && os.Getenv("CODEFORGE_RELEASE_CHECK") == "" {
		t.Skip("only checked for a release; run make release-check")
	}
	s, err := LoadStability("testdata/stability.json")
	require.NoError(t, err)
	require.Equal(t, Fingerprint(), s.Fingerprint, "the review prompts changed since the stability eval last ran: run `make eval-stability` from a terminal and commit testdata/stability.json")
}

func TestStability_Compare(t *testing.T) {
	was := Stability{Models: []string{"a", "b"}, Cases: 4, Recall: 0.98, Agreement: 0.97, Overlap: 0.70, Late: 0.20}
	near := was
	near.Recall, near.Late = 0.95, 0.27
	require.NoError(t, near.Compare(was), "a few points are chance")
	for name, worsen := range map[string]func(*Stability){
		"recall":    func(s *Stability) { s.Recall = 0.90 },
		"agreement": func(s *Stability) { s.Agreement = 0.90 },
		"overlap":   func(s *Stability) { s.Overlap = 0.55 },
		"late":      func(s *Stability) { s.Late = 0.40 },
	} {
		s := was
		worsen(&s)
		require.ErrorIs(t, s.Compare(was), ErrLessSteady, name)
		s.Models = []string{"c"}
		require.NoError(t, s.Compare(was), "other models are not compared")
	}
}
