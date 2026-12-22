package review

import (
	"context"
	"errors"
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
			require.Equal(t, tt.name == "a test that does not compile proves nothing", strings.Contains(p.Broken, "undefinedCall"), "the gate says why no test ran")
			p.Tests, p.Answer, p.Broken = nil, "", ""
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

// TestProve_RunsInThisRepository runs a proof in codeforge's own module, with its dependencies and the go version it asks
// for: every proof once failed here because the installed go was older than go.mod's, and nothing said so.
func TestProve_RunsInThisRepository(t *testing.T) {
	skipInWorkSandbox(t, "proof tests start a sandbox of their own")
	run := SandboxedGo(t.Context())
	if run == nil {
		t.Skip("no OS sandbox here")
	}
	repo, err := filepath.Abs("../..")
	require.NoError(t, err)
	code := "package text\n\nimport (\n\t\"testing\"\n\n\t\"github.com/stretchr/testify/require\"\n)\n\nfunc TestProofRuns(t *testing.T) { require.Equal(t, 1, 2, \"it ran\") }\n"
	got, out, failure := runProof(t.Context(), run, repo, t.TempDir(), ProofTest{Finding: 1, File: "src/text/codeforge_proof_1_test.go", Name: "TestProofRuns", Code: code})
	require.Equal(t, testFails, got, out)
	require.Equal(t, "it ran", failure)
}

func TestRunProof_LeavesTheToolchainToGo(t *testing.T) {
	var env []string
	run := func(_ context.Context, _ string, e []string, _ ...string) ([]byte, error) { env = e; return nil, nil }
	runProof(t.Context(), run, t.TempDir(), t.TempDir(), ProofTest{Finding: 1, File: "a/a_test.go", Name: "TestA"})
	for _, kv := range env {
		require.NotContains(t, kv, "GOTOOLCHAIN", "a module may need a newer go than the installed one")
	}
}

var errGoTest = errors.New("exit status 1")

// goAnswers stands in for go test: each run gives the next output, and one holding FAIL is a failing run.
func goAnswers(outs ...string) GoRunner {
	i := 0
	return func(context.Context, string, []string, ...string) ([]byte, error) {
		out := outs[min(i, len(outs)-1)]
		i++
		if strings.Contains(out, "FAIL") || strings.Contains(out, "go: ") {
			return []byte(out), errGoTest
		}
		return []byte(out), nil
	}
}

func TestProve_ATestDecidesABlockerNoSecondRunRepeated(t *testing.T) {
	f := Finding{File: "page/page.go", Line: 4, What: "r: the last item is dropped"}
	other := Finding{File: "page/page.go", Line: 1, What: "r: both raised this"}
	answer := proofBlock("1", "page/proof_test.go", "TestProofA", keepsAll)
	prove := func(run GoRunner) (JuryResult, Proof) {
		return Prove(t.Context(), proofRepo(t), "main", "brief", proofWriter{answer: answer}, run,
			JuryResult{Blocking: []Finding{other, f}, Unrepeated: []Finding{f}}, JuryOptions{})
	}
	res, p := prove(goAnswers("ok  \tproof/page"))
	require.Equal(t, 1, p.Refuted)
	require.Equal(t, []Finding{other}, res.Blocking, "a passing test takes only its own finding off")
	require.Len(t, res.Doubted, 1, "it is shown, never dropped")
	require.Contains(t, res.Doubted[0].What, "TestProofA tests it and passes")

	res, p = prove(goAnswers("--- FAIL: TestProofA (0.00s)\n    a_test.go:9: got 2\nFAIL", "ok  \tproof/page"))
	require.Equal(t, 1, p.Proven)
	require.Len(t, res.Blocking, 2)
	require.Contains(t, res.Blocking[1].What, "proven: TestProofA")

	newCode := []string{"--- FAIL: TestProofA (0.00s)\n    a_test.go:9: got 2\nFAIL", "FAIL\tproof/page [build failed]"}
	res, p = prove(goAnswers(newCode...))
	require.Equal(t, Proof{Ran: true, Tried: 1, Written: 1, Shown: 1}, Proof{Ran: p.Ran, Tried: p.Tried, Written: p.Written, Proven: p.Proven, Shown: p.Shown})
	require.Len(t, res.Blocking, 2, "it blocked before the test and still does")
	res, p = Prove(t.Context(), proofRepo(t), "main", "brief", proofWriter{answer: answer}, goAnswers(newCode...), JuryResult{Leads: []Finding{f}}, JuryOptions{})
	require.True(t, res.Passed(), "what a test of new code expects is the writer's word, so a lead stays a lead")
	require.Contains(t, res.Leads[0].What, "shown in new code: TestProofA")
	res, _ = Prove(t.Context(), proofRepo(t), "main", "brief", proofWriter{answer: answer}, goAnswers(newCode...), JuryResult{Should: []Finding{f}, Suspects: []Finding{f}}, JuryOptions{})
	require.False(t, res.Passed(), "a wrong condition in new code blocks")
	res, _ = Prove(t.Context(), proofRepo(t), "main", "brief", proofWriter{answer: answer}, goAnswers(newCode...), JuryResult{Should: []Finding{f}, Suspects: []Finding{f}}, lateOpts())
	require.True(t, res.Passed(), "not in a follow-up round, on code the last round let pass")
	res, _ = Prove(t.Context(), proofRepo(t), "main", "brief", proofWriter{answer: answer}, goAnswers(newCode[0], "ok"), JuryResult{Leads: []Finding{f}}, lateOpts())
	require.False(t, res.Passed(), "what the change broke blocks in any round")

	res, p = prove(goAnswers("go: go.mod requires go >= 9.9 (running go 1.27; GOTOOLCHAIN=local)"))
	require.Len(t, res.Blocking, 2, "a test that cannot run is no evidence")
	require.Contains(t, p.Broken, "go.mod requires go >= 9.9", "and the gate says why")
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
