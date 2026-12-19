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
		"ps aux | grep go":                      viewer,
		"ps aux | grep -v grep | grep go":       viewer,
		"ps aux | grep -r x .":                  {Viewer: true, Others: true},
		"ps aux | grep -rn API_KEY":             {Viewer: true, Others: true},
		"ps aux | grep -f .env":                 {Viewer: true, Others: true},
		"ps aux | grep --file=.env":             {Viewer: true, Others: true},
		"ps aux | grep -e x":                    {Viewer: true, Others: true},
		"ps aux | tail -n 100 < .env":           {Viewer: true, Others: true},
		"codeforge gate | head -c 9000 < k":     {Codeforge: true, Others: true},
		"codeforge gate \"$(cat .env)\"":        {Codeforge: true, Others: true},
		"codeforge gate `cat k`":                {Codeforge: true, Others: true},
		"ps $(cat .env)":                        {Viewer: true, Others: true},
		"ps aux | wc --files0-from=k":           {Viewer: true, Others: true},
		"ps aux | head -n5":                     viewer,
		"/bin/ps aux":                           viewer,
		"./ps aux":                              others,
		"bin/tail -n 5":                         others,
		"PATH=./bin:$PATH ps aux":               others,
		"./codeforge gate":                      others,
		"/tmp/x/codeforge gate":                 others,
		"go test ./...":                         others,
		"bash -c 'codeforge gate'":              others,
		"":                                      {},
	} {
		require.Equal(t, want, ReadSandboxLine(line), line)
	}
}
