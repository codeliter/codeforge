package review

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Asker answers a prompt that wants no verdict. EmpryoReviewer is one; Prove needs it to have tests written.
type Asker interface {
	Ask(ctx context.Context, prompt string) (string, error)
}

// GoRunner runs go with args in dir with env added, inside whatever sandbox the caller set up. It returns the combined
// output; a non-zero exit is an error that still carries it.
type GoRunner func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error)

// maxProofs bounds what one gate run pays for proofs: each is a test to write and two test runs.
const maxProofs = 4

// proveNote turns a review brief into a request for failing tests. Each test is to show one finding's bug on the
// changed code; the run decides, so a test that passes or does not compile proves nothing and costs only itself.
const proveNote = "\n\nReviewers raised the findings below without enough agreement to block on them. For each one you can, write a " +
	"Go test that fails on the code as it is now because of exactly that bug, and would pass once it is fixed. Read the code " +
	"first; use only the package's existing API. Put each test in its own new _test.go file in the package of the code it " +
	"tests, in the same package clause as that package's other test files. Skip a finding you cannot show with a test.\n" +
	"Answer with one fenced go block per test and nothing else. The block's first line names the finding, the file and the " +
	"test function, exactly like this:\n// proof 2: path/to/pkg/name_proof_test.go TestProofWhatBreaks\n"

var proofHeader = regexp.MustCompile(`^// proof (\d+): (\S+_test\.go) (Test[A-Za-z0-9_]+)\s*$`)

// ProofTest is one test Prove ran: the finding it was written for, where it ran and what it showed.
type ProofTest struct {
	Finding int
	File    string
	Name    string
	Code    string
	// Head is how the test went on the change; Base, on the base the change starts from.
	Head, Base testOutcome
	// Output is the end of the last run's output, to tell a test that did not compile from one that failed.
	Output string
}

type testOutcome int

const (
	testUnusable testOutcome = iota // it did not compile or the run went wrong: no evidence
	testFails
	testPasses
)

func (o testOutcome) String() string {
	return [...]string{"unusable", "fails", "passes"}[o]
}

// Proof says what Prove did.
type Proof struct {
	Ran bool
	// Tried findings had a test asked for; Written of them got a test that compiled; Proven got one that fails on the
	// change and not on its base, and now block.
	Tried, Written, Proven int
	Tests                  []ProofTest
	// Answer is the end of the writer's answer when no test in it could be read.
	Answer string
}

// Prove settles non-blocking findings by running code, not by asking another model. Leads and doubted findings are a
// review's least certain: one model raised them and no other agreed. A test is the one judge that answers the same way
// every time, so the first reviewer writes a failing test for each and the gate runs it: on the change, and on the base
// the change starts from. A test that fails on the change and passes on the base, or cannot build there because the
// code is new, proves a bug the change brings, and its finding blocks with the test named. A test that passes, does not
// compile, or fails on the base too proves nothing, and its finding stays where it was. Only Go packages are tried.
//
// The tests asked for are cached with the jury's verdicts, in res.Settled, so a rerun on the same tree runs the same
// tests and reaches the same result.
func Prove(ctx context.Context, repo, base, brief string, writer Reviewer, run GoRunner, res JuryResult, opts JuryOptions) (JuryResult, Proof) {
	var p Proof
	// The lists are edited below; the caller's slices must not change under it.
	res.Blocking, res.Leads, res.Doubted = slices.Clone(res.Blocking), slices.Clone(res.Leads), slices.Clone(res.Doubted)
	ask, ok := writer.(Asker)
	if !ok || run == nil {
		return res, p
	}
	type candidate struct {
		f    Finding
		lead bool
	}
	var cands []candidate
	for _, f := range res.Leads {
		cands = append(cands, candidate{f, true})
	}
	for _, f := range res.Doubted {
		cands = append(cands, candidate{f, false})
	}
	cands = slices.DeleteFunc(cands, func(c candidate) bool {
		return !strings.HasSuffix(c.f.File, ".go") || strings.HasSuffix(c.f.File, "_test.go")
	})
	cands = cands[:min(len(cands), maxProofs)]
	if len(cands) == 0 {
		return res, p
	}
	if d, ok := ctx.Deadline(); ok && time.Until(d) < 2*MinRun {
		return res, p
	}
	p.Ran, p.Tried = true, len(cands)

	var list strings.Builder
	for i, c := range cands {
		fmt.Fprintf(&list, "%d. %s:%d %s\n", i+1, c.f.File, c.f.Line, c.f.What)
	}
	key := "prove:" + writer.Name() + ":" + CacheKey(list.String())
	out := ""
	if v, ok := cached(opts, key); ok {
		out = v.Summary
	} else {
		var err error
		if out, err = ask.Ask(ctx, brief+proveNote+list.String()); err != nil && strings.TrimSpace(out) == "" {
			return res, p
		}
		// The answer is kept as a verdict's summary, so the verdict cache carries it like Settle's answers.
		res.Settled = append(res.Settled, Vote{Reviewer: key, Verdict: Verdict{Verdict: proofVerdict, Summary: out}})
	}

	scratch, err := os.MkdirTemp("", "codeforge-proof-")
	if err != nil {
		return res, p
	}
	defer os.RemoveAll(scratch)
	baseTree := ""
	tests := proofTests(out, len(cands))
	if len(tests) == 0 {
		p.Answer = tail(out)
	}
	for _, t := range tests {
		if !testPackage(repo, t.File) {
			t.Output = "not a new file in an existing package"
			p.Tests = append(p.Tests, t)
			continue
		}
		t.Head, t.Output = runProof(ctx, run, repo, scratch, t)
		if t.Head == testUnusable {
			p.Tests = append(p.Tests, t)
			continue
		}
		p.Written++
		if t.Head == testFails {
			if baseTree == "" {
				baseTree = exportBase(ctx, repo, base, scratch)
			}
			t.Base = testUnusable
			if baseTree != "" {
				t.Base, _ = runProof(ctx, run, baseTree, scratch, t)
			}
		}
		p.Tests = append(p.Tests, t)
	}

	proven := map[int]ProofTest{}
	for _, t := range p.Tests {
		if t.Head == testFails && t.Base != testFails {
			if _, seen := proven[t.Finding]; !seen {
				proven[t.Finding] = t
			}
		}
	}
	for i, c := range cands {
		t, ok := proven[i+1]
		if !ok {
			continue
		}
		p.Proven++
		from := &res.Doubted
		if c.lead {
			from = &res.Leads
		}
		if k := slices.Index(*from, c.f); k >= 0 {
			*from = slices.Delete(*from, k, k+1)
		}
		c.f.What += " (proven: " + t.Name + " in " + t.File + " fails on the change)"
		res.Blocking = append(res.Blocking, c.f)
	}
	slices.SortStableFunc(res.Blocking, compareFindings)
	return res, p
}

// proofTests reads the go blocks of an answer, keeping those whose header names a finding in 1..n and a test file
// inside the repository.
func proofTests(out string, n int) []ProofTest {
	var tests []ProofTest
	parts := strings.Split(out, "```go")
	for _, part := range parts[1:] {
		code, _, closed := strings.Cut(part, "```")
		if !closed {
			continue
		}
		code = strings.TrimLeft(code, "\r\n")
		header, _, _ := strings.Cut(code, "\n")
		m := proofHeader.FindStringSubmatch(strings.TrimSpace(header))
		if m == nil {
			continue
		}
		k, _ := strconv.Atoi(m[1]) //nolint:errcheck // the pattern holds only digits
		file := filepath.ToSlash(filepath.Clean(m[2]))
		if k < 1 || k > n || filepath.IsAbs(file) || slices.Contains(strings.Split(file, "/"), "..") ||
			!strings.Contains(code, "func "+m[3]+"(") {
			continue
		}
		tests = append(tests, ProofTest{Finding: k, File: file, Name: m[3], Code: code})
	}
	return tests
}

// testPackage reports whether file would sit in an existing Go package of the repository as a new file.
func testPackage(repo, file string) bool {
	if _, err := os.Stat(filepath.Join(repo, file)); err == nil {
		return false
	}
	dir := filepath.Join(repo, filepath.Dir(file))
	matches, _ := filepath.Glob(filepath.Join(dir, "*.go")) //nolint:errcheck // a bad pattern cannot happen here
	return len(matches) > 0
}

// runProof runs one test in tree, added through go's file overlay so the tree itself is never written.
func runProof(ctx context.Context, run GoRunner, tree, scratch string, t ProofTest) (testOutcome, string) {
	src := filepath.Join(scratch, strconv.Itoa(t.Finding)+"_"+t.Name+".go")
	if err := os.WriteFile(src, []byte(t.Code), cacheFilePerm); err != nil {
		return testUnusable, err.Error()
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(tree, t.File): src}})
	if err != nil {
		return testUnusable, err.Error()
	}
	ov := filepath.Join(scratch, "overlay-"+strconv.Itoa(t.Finding)+"-"+filepath.Base(tree)+".json")
	if err := os.WriteFile(ov, overlay, cacheFilePerm); err != nil {
		return testUnusable, err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, proofTimeout)
	defer cancel()
	pkg := "./" + filepath.ToSlash(filepath.Dir(t.File))
	out, err := run(ctx, tree, []string{"TMPDIR=" + scratch, "GOTMPDIR=" + scratch, "GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod"},
		"test", "-overlay", ov, "-count=1", "-run", "^"+t.Name+"$", pkg)
	return outcomeOf(string(out), err, t.Name), tail(string(out))
}

// proofVerdict marks a cached answer of Prove's: the tests it was given, not a review's verdict.
const proofVerdict = "proof"

// proofTimeout bounds one test run; a test that hangs proves nothing.
const proofTimeout = 90 * time.Second

func outcomeOf(out string, err error, name string) testOutcome {
	switch {
	case strings.Contains(out, "[build failed]") || strings.Contains(out, "[setup failed]"):
		return testUnusable
	case strings.Contains(out, "no tests to run"):
		return testUnusable
	case err == nil:
		return testPasses
	case strings.Contains(out, "--- FAIL: "+name+" "):
		return testFails
	default:
		return testUnusable
	}
}

// exportBase writes the base commit's tree under scratch, so a test can run against the code before the change.
func exportBase(ctx context.Context, repo, base, scratch string) string {
	if base == "" {
		return ""
	}
	dir := filepath.Join(scratch, "base")
	if err := os.MkdirAll(dir, cacheDirPerm); err != nil {
		return ""
	}
	archive := exec.CommandContext(ctx, "git", "-C", repo, "archive", "--format=tar", base)
	untar := exec.CommandContext(ctx, "tar", "-x", "-C", dir)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return ""
	}
	untar.Stdin = pipe
	if err := untar.Start(); err != nil {
		return ""
	}
	if err := archive.Run(); err != nil {
		_ = untar.Wait() //nolint:errcheck // the archive already failed; this only reaps tar
		return ""
	}
	if err := untar.Wait(); err != nil {
		return ""
	}
	return dir
}
