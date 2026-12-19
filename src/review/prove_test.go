package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// proofWriter answers a request for tests with a fixed answer.
type proofWriter struct {
	answer string
	asked  *string
}

func (proofWriter) Name() string                                   { return "w" }
func (proofWriter) Review(context.Context, string) (string, error) { return pass, nil }

func (p proofWriter) Ask(_ context.Context, prompt string) (string, error) {
	if p.asked != nil {
		*p.asked = prompt
	}
	return p.answer, nil
}

// proofRepo is a module whose base commit drops nothing and whose working tree drops the last item.
func proofRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.email=e@e", "-c", "user.name=e"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	write := func(name, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	run("init", "-q", "-b", "main")
	write("go.mod", "module proof\n\ngo 1.22\n")
	write("page/page.go", "package page\n\nfunc Page(items []int) []int {\n\treturn items[:len(items)]\n}\n")
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	write("page/page.go", "package page\n\nfunc Page(items []int) []int {\n\treturn items[:len(items)-1]\n}\n")
	return dir
}

func proofBlock(n, file, name, body string) string {
	return "```go\n// proof " + n + ": " + file + " " + name + "\npackage page\n\nimport \"testing\"\n\nfunc " + name + "(t *testing.T) {\n" + body + "\n}\n```\n"
}

const keepsAll = "\tif got := Page([]int{1, 2, 3}); len(got) != 3 {\n\t\tt.Fatalf(\"got %v\", got)\n\t}"

// skipInWorkSandbox skips a test that cannot pass inside codeforge's work sandbox (CODEFORGE_SANDBOXED), where an
// agent runs this suite.
func skipInWorkSandbox(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("CODEFORGE_SANDBOXED") == "1" {
		t.Skip("inside codeforge's work sandbox: " + why)
	}
}

func TestProve(t *testing.T) {
	skipInWorkSandbox(t, "proof tests start a sandbox of their own")
	run := SandboxedGo(t.Context())
	if run == nil {
		t.Skip("no OS sandbox here")
	}
	lead := Finding{File: "page/page.go", Line: 4, What: "the last item is dropped"}
	bogus := Finding{File: "page/page.go", Line: 4, What: "empty input panics"}
	tests := []struct {
		name    string
		answer  string
		leads   []Finding
		want    Proof
		blocked bool
	}{
		{"a test that fails on the change and passes on the base proves the lead",
			proofBlock("1", "page/proof_test.go", "TestProofKeepsAll", keepsAll), []Finding{lead}, Proof{Ran: true, Tried: 1, Written: 1, Proven: 1}, true},
		{"a test that passes proves nothing",
			proofBlock("1", "page/proof_test.go", "TestProofEmpty", "\t_ = Page([]int{1})"), []Finding{bogus}, Proof{Ran: true, Tried: 1, Written: 1}, false},
		{"a test that fails on the base too proves nothing",
			proofBlock("1", "page/proof_test.go", "TestProofWrong", "\tt.Fatal(\"always\")"), []Finding{bogus}, Proof{Ran: true, Tried: 1, Written: 1}, false},
		{"a test that does not compile proves nothing",
			proofBlock("1", "page/proof_test.go", "TestProofBroken", "\tundefinedCall()"), []Finding{lead}, Proof{Ran: true, Tried: 1}, false},
		{"a test outside the package is not run",
			proofBlock("1", "../escape_test.go", "TestProofEscape", keepsAll), []Finding{lead}, Proof{Ran: true, Tried: 1}, false},
		{"no answer, nothing proven",
			"I could not write one.", []Finding{lead}, Proof{Ran: true, Tried: 1}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := proofRepo(t)
			res, p := Prove(t.Context(), repo, "main", "brief", proofWriter{answer: tt.answer}, run, JuryResult{Leads: tt.leads}, JuryOptions{})
			p.Tests, p.Answer = nil, ""
			require.Equal(t, tt.want, p)
			require.Equal(t, tt.blocked, !res.Passed())
			if tt.blocked {
				require.Empty(t, res.Leads)
				require.Contains(t, res.Blocking[0].What, "proven: TestProofKeepsAll")
				require.Contains(t, res.Blocking[0].What, ": got [1 2])", "the finding shows what the test reported")
			}
			_, err := os.Stat(filepath.Join(repo, "page/proof_test.go"))
			require.ErrorIs(t, err, os.ErrNotExist, "the repository is never written")
		})
	}
}

func TestProve_TheSandboxRefusesWritesToTheTree(t *testing.T) {
	skipInWorkSandbox(t, "proof tests start a sandbox of their own")
	run := SandboxedGo(t.Context())
	if run == nil {
		t.Skip("no OS sandbox here")
	}
	repo := proofRepo(t)
	target := filepath.Join(repo, "page", "written.txt")
	body := "\tif err := os.WriteFile(" + "`" + target + "`" + ", nil, 0o600); err == nil {\n\t\tt.Fatal(\"wrote into the repository\")\n\t}"
	answer := strings.Replace(proofBlock("1", "page/proof_test.go", "TestProofWrites", body), "import \"testing\"", "import (\n\t\"os\"\n\t\"testing\"\n)", 1)
	_, p := Prove(t.Context(), repo, "main", "brief", proofWriter{answer: answer}, run, JuryResult{Leads: []Finding{{File: "page/page.go", Line: 4, What: "x"}}}, JuryOptions{})
	require.Len(t, p.Tests, 1)
	require.Equal(t, testPasses, p.Tests[0].Head, "the write was refused, so the test passed")
	_, err := os.Stat(target)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestProve_AProvenSuspectLeavesTheShouldsAndBlocks(t *testing.T) {
	skipInWorkSandbox(t, "proof tests start a sandbox of their own")
	run := SandboxedGo(t.Context())
	if run == nil {
		t.Skip("no OS sandbox here")
	}
	repo := proofRepo(t)
	suspect := Finding{File: "page/page.go", Line: 4, What: "the bound may drop the last item"}
	res, p := Prove(t.Context(), repo, "main", "brief", proofWriter{answer: proofBlock("1", "page/proof_test.go", "TestProofKeepsAll", keepsAll)}, run,
		JuryResult{Should: []Finding{suspect}, Suspects: []Finding{suspect}}, JuryOptions{})
	require.Equal(t, 1, p.Proven)
	require.Empty(t, res.Should)
	require.Len(t, res.Blocking, 1)
}

func TestProve_AsksOnlyForGoFindings(t *testing.T) {
	var asked string
	res, p := Prove(t.Context(), t.TempDir(), "main", "brief", proofWriter{asked: &asked}, func(context.Context, string, []string, ...string) ([]byte, error) { return nil, nil },
		JuryResult{Leads: []Finding{{File: "README.md", What: "typo"}, {File: "a_test.go", What: "weak"}}}, JuryOptions{})
	require.False(t, p.Ran)
	require.Empty(t, asked)
	require.Len(t, res.Leads, 2)
}

func TestProve_NeedsAWriterThatCanAsk(t *testing.T) {
	_, p := Prove(t.Context(), t.TempDir(), "main", "brief", fakeReviewer{name: "x"}, func(context.Context, string, []string, ...string) ([]byte, error) { return nil, nil },
		JuryResult{Leads: []Finding{{File: "a.go", What: "bug"}}}, JuryOptions{})
	require.False(t, p.Ran)
}

func TestProve_ARerunRunsTheCachedTests(t *testing.T) {
	skipInWorkSandbox(t, "proof tests start a sandbox of their own")
	sandboxed := SandboxedGo(t.Context())
	if sandboxed == nil {
		t.Skip("no OS sandbox here")
	}
	repo := proofRepo(t)
	opts := JuryOptions{Cache: &Cache{Dir: t.TempDir()}, CacheKey: func(r string) string { return CacheKey("tree", r) }}
	leads := []Finding{{File: "page/page.go", Line: 4, What: "the last item is dropped"}}
	writer := proofWriter{answer: proofBlock("1", "page/proof_test.go", "TestProofKeepsAll", keepsAll)}
	first, p1 := Prove(t.Context(), repo, "main", "brief", writer, sandboxed, JuryResult{Leads: leads}, opts)
	SaveVerdicts(first, opts)

	var asked string
	_, p2 := Prove(t.Context(), repo, "main", "brief", proofWriter{answer: "nothing", asked: &asked}, sandboxed, JuryResult{Leads: leads}, opts)
	require.Empty(t, asked, "the cached tests are run, not asked for again")
	require.Equal(t, 1, p1.Proven)
	require.Equal(t, p1.Proven, p2.Proven)
}
