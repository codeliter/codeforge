package review

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProofTests(t *testing.T) {
	const test = "package page\n\nimport \"testing\"\n\nfunc TestProofX(t *testing.T) {}\n"
	block := func(head string) string { return "```go\n" + head + test + "```\n" }
	two := []string{"page/page.go", "store/user.go"}
	tests := []struct {
		name   string
		answer string
		files  []string
		want   []ProofTest
	}{
		{"the header asked for", block("// proof 2: store/user_proof_test.go TestProofX\n"), two,
			[]ProofTest{{Finding: 2, File: "store/user_proof_test.go", Name: "TestProofX"}}},
		{"the finding named in the text before", "Finding #1, the last item:\n" + block(""), two,
			[]ProofTest{{Finding: 1, File: "page/codeforge_proof_1_test.go", Name: "TestProofX"}}},
		{"file and finding in prose", "For proof 2, put this in `store/find_test.go`:\n" + block(""), two,
			[]ProofTest{{Finding: 2, File: "store/find_test.go", Name: "TestProofX"}}},
		{"one finding needs no number", block("// shows the dropped item\n"), two[:1],
			[]ProofTest{{Finding: 1, File: "page/codeforge_proof_1_test.go", Name: "TestProofX"}}},
		{"the nearest mention wins", "Proof 1 was skipped. Proof 2:\n" + block(""), two,
			[]ProofTest{{Finding: 2, File: "store/codeforge_proof_2_test.go", Name: "TestProofX"}}},
		{"golang fence", "```golang\n// proof 1\n" + test + "```", two,
			[]ProofTest{{Finding: 1, File: "page/codeforge_proof_1_test.go", Name: "TestProofX"}}},
		{"no number with two findings", block(""), two, nil},
		{"a finding out of range", block("// proof 3\n"), two, nil},
		{"a file outside the repository", block("// proof 1: ../x_test.go\n"), two, nil},
		{"no test function", "```go\n// proof 1\npackage page\n```", two, nil},
		{"an unclosed block", "```go\n// proof 1\n" + test, two, nil},
		{"a refusal", "Finding 1 is intended behaviour, so a test would not show a bug.", two, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := proofTests(tt.answer, tt.files)
			for i := range got {
				got[i].Code = ""
			}
			require.Equal(t, tt.want, got)
		})
	}
}
