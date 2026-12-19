package guard

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadSandboxLine(t *testing.T) {
	cf, viewer, others := SandboxLine{Codeforge: true}, SandboxLine{Viewer: true}, SandboxLine{Others: true}
	for line, want := range map[string]SandboxLine{
		"codeforge gate":                        cf,
		"CODEFORGE_X=1 codeforge gate":          cf,
		"codeforge gate 2>&1 | tail -n 50":      cf,
		"codeforge gate | head -c 8000 | wc -l": cf,
		"/usr/local/bin/codeforge explain":      cf,
		"codeforge gate; cat .env":              {Codeforge: true, Others: true},
		"codeforge gate | tail .env":            {Codeforge: true, Others: true},
		"codeforge gate | tail secrets":         {Codeforge: true, Others: true},
		"ps aux | head -n 20":                   viewer,
		"ps aux | grep go":                      {Viewer: true, Others: true},
		"go test ./...":                         others,
		"bash -c 'codeforge gate'":              others,
		"":                                      {},
	} {
		require.Equal(t, want, ReadSandboxLine(line), line)
	}
}
