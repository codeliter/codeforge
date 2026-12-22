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
	"unicode"

	"github.com/codeliter/codeforge/src/text"
)

// Asker answers a prompt that wants no verdict. EmpryoReviewer is one; Prove needs it to have tests written.
type Asker interface {
	Ask(ctx context.Context, prompt string) (string, error)
}

// GoRunner runs go with args in dir with env added, inside whatever sandbox the caller set up. It returns the combined
// output; a non-zero exit is an error that still carries it.
type GoRunner func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error)

// maxProofs bounds what one gate run pays for proofs: each is a test to write and two test runs.
const maxProofs = 6

// proveNote turns a review brief into a request for failing tests. Each test is to show one finding's bug on the
// changed code; the run decides, and a test that does not compile proves nothing and costs only itself.
const proveNote = "\n\nReviewers raised the findings below without full agreement. For each one you can, write a " +
	"Go test that calls the code with the input the finding names and asserts the correct result, so it fails on the code as it is now " +
	"because of exactly that bug, and would pass once it is fixed. Assert the result itself, never only that the call returns. Read the code " +
	"first; use only the package's existing API. Put each test in its own new _test.go file in the package of the code it " +
	"tests, in the same package clause as that package's other test files. Skip a finding you cannot show with a test.\n" +
	"Answer with one fenced go block per test and nothing else. The block's first line names the finding, the file and the " +
	"test function, exactly like this:\n// proof 2: path/to/pkg/name_proof_test.go TestProofWhatBreaks\n"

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
	// Failure is what the test reported when it failed on the change, so a finding shows what actually broke.
	Failure string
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
	// change and passes on its base, and now block; Shown got one that fails in code the base does not have.
	Tried, Written, Proven, Shown int
	// Refuted blocking findings no second run repeated had a test that passes on the change; they no longer block.
	Refuted int
	Tests   []ProofTest
	// Broken is why no test ran, from the first one's output, when tests were written and none could be used.
	Broken string
	// Answer is the end of the writer's answer when no test in it could be read.
	Answer string
}

// Prove settles non-blocking findings by running code, not by asking another model. Leads and doubted findings are a
// review's least certain: one model raised them and no other agreed. A test is the one judge that answers the same way
// every time, so the first reviewer writes a failing test for each and the gate runs it: on the change, and on the base
// the change starts from. A test that fails on the change and passes on the base proves the change broke something that
// worked, and its finding blocks with the test named. When the test cannot build on the base because the code is new,
// what it expects is only the writer's word: nearly every such test fails, for a different edge case each run, so its
// finding names the test and stays where it was. Suspects are the exception: a wrong condition in new code blocks on such
// a test, since that is the bug reviewers most often name and do not settle, unless it is late (opts.Late): the last round
// read that code and let it pass. A test that passes, does not compile, or fails on the base too proves
// nothing. Only Go packages are tried.
//
// A blocking finding only the other family's check agreed with (res.Unrepeated) is tried first. The check agrees with
// nearly everything, so there the test decides: one that fails names the proof, and one that passes, for a finding the
// second run did not raise either, moves it to Doubted. Without a usable test it stays blocking.
//
// The tests asked for are cached with the jury's verdicts, in res.Settled, so a rerun on the same tree runs the same
// tests and reaches the same result.
func Prove(ctx context.Context, repo, base, brief string, writer Reviewer, run GoRunner, res JuryResult, opts JuryOptions) (JuryResult, Proof) {
	var p Proof
	// The lists are edited below; the caller's slices must not change under it.
	res.Blocking, res.Leads, res.Doubted, res.Should = slices.Clone(res.Blocking), slices.Clone(res.Leads), slices.Clone(res.Doubted), slices.Clone(res.Should)
	ask, ok := writer.(Asker)
	if !ok || run == nil {
		return res, p
	}
	type candidate struct {
		f       Finding
		lead    bool
		suspect bool
		blocks  bool
	}
	var cands []candidate
	for _, f := range res.Unrepeated {
		cands = append(cands, candidate{f: f, blocks: true})
	}
	for _, f := range res.Leads {
		cands = append(cands, candidate{f: f, lead: true})
	}
	for _, f := range res.Doubted {
		cands = append(cands, candidate{f: f})
	}
	// Suspects come last: a lead or a doubted finding was blocking to someone, a suspect only a should.
	for _, f := range res.Suspects {
		cands = append(cands, candidate{f: f, suspect: true})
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
	files := make([]string, len(cands))
	for i, c := range cands {
		files[i] = c.f.File
	}
	tests := proofTests(out, files)
	if len(tests) == 0 {
		p.Answer = tail(out)
	}
	for _, t := range tests {
		if !testPackage(repo, t.File) {
			t.Output = "not a new file in an existing package"
			p.Tests = append(p.Tests, t)
			continue
		}
		t.Head, t.Output, t.Failure = runProof(ctx, run, repo, scratch, t)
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
				t.Base, _, _ = runProof(ctx, run, baseTree, scratch, t)
			}
		}
		p.Tests = append(p.Tests, t)
	}

	if p.Written == 0 && len(p.Tests) > 0 {
		p.Broken = printableLine(p.Tests[0].Output)
	}

	proven, passed, failed := map[int]ProofTest{}, map[int]ProofTest{}, map[int]bool{}
	for _, t := range p.Tests {
		switch t.Head {
		case testPasses:
			passed[t.Finding] = t
		case testFails:
			failed[t.Finding] = true
		}
		if t.Head == testFails && t.Base != testFails {
			if _, seen := proven[t.Finding]; !seen {
				proven[t.Finding] = t
			}
		}
	}
	for i, c := range cands {
		t, ok := proven[i+1]
		if pt, passes := passed[i+1]; c.blocks && passes && !failed[i+1] {
			if k := slices.Index(res.Blocking, c.f); k >= 0 {
				res.Blocking = slices.Delete(res.Blocking, k, k+1)
				c.f.What += " (doubted: " + pt.Name + " tests it and passes on the change, and no second run raised it)"
				res.Doubted = append(res.Doubted, c.f)
				p.Refuted++
			}
			continue
		}
		if !ok {
			continue
		}
		from := &res.Doubted
		switch {
		case c.blocks:
			from = &res.Blocking
		case c.lead:
			from = &res.Leads
		case c.suspect:
			from = &res.Should
		}
		if k := slices.Index(*from, c.f); k >= 0 {
			*from = slices.Delete(*from, k, k+1)
		}
		to, word := &res.Blocking, "proven"
		late := opts.Late != nil && opts.Late(c.f)
		if t.Base != testPasses && (!c.suspect || late) {
			to, word = from, "shown in new code"
			p.Shown++
		} else {
			p.Proven++
		}
		c.f.What += " (" + word + ": " + t.Name + " in " + t.File + " fails on the change"
		if t.Failure != "" {
			// The test may fail for another reason than the one it was written for; what it reported shows which.
			c.f.What += ": " + t.Failure
		}
		c.f.What += ")"
		*to = append(*to, c.f)
	}
	slices.SortStableFunc(res.Blocking, compareFindings)
	slices.SortStableFunc(res.Doubted, compareFindings)
	slices.SortStableFunc(res.Leads, compareFindings)
	return res, p
}

// proofTests reads the go blocks of an answer, keeping those whose header names a finding in 1..n and a test file
// inside the repository.
// proofTests reads the go blocks of an answer. A model does not always keep to the header asked for, so each block is
// read for what it needs wherever the answer put it: the finding's number ("proof 2", "finding #2") in the block's
// opening comments or the text just before it, the test file named there, and the first test function in the code. With
// one finding the number may be left out; without a file named the test goes next to the finding's code. files[k-1] is
// finding k's file. A block without a package clause, a test function or a file inside the repository is skipped.
func proofTests(out string, files []string) []ProofTest {
	var tests []ProofTest
	rest := out
	for {
		start := strings.Index(rest, "```go")
		if start < 0 {
			return tests
		}
		lead := rest[max(0, start-proofLead):start]
		body := rest[start+len("```go"):]
		body = strings.TrimPrefix(body, "lang")
		code, after, closed := strings.Cut(body, "```")
		if !closed {
			return tests
		}
		rest = after
		code = strings.TrimLeft(code, "\r\n")
		if t, ok := proofTest(code, leadingComments(code), lead, files); ok {
			tests = append(tests, t)
		}
	}
}

// proofLead is how much of the text before a block may name its finding and file.
const proofLead = 400

var (
	proofNumber = regexp.MustCompile(`(?i)\b(?:proof|finding)\s*#?\s*(\d+)`)
	proofFile   = regexp.MustCompile(`([A-Za-z0-9_./-]+_test\.go)`)
	proofFunc   = regexp.MustCompile(`func (Test[A-Za-z0-9_]*)\(\w+ \*testing\.T\)`)
)

// proofTest reads one block. Its own opening comments win over the text before it, and in that text the mention
// nearest the block wins, since an earlier one can belong to the previous block.
func proofTest(code, comments, lead string, files []string) (ProofTest, bool) {
	find := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(comments); m != nil {
			return m[1]
		}
		if all := re.FindAllStringSubmatch(lead, -1); len(all) > 0 {
			return all[len(all)-1][1]
		}
		return ""
	}
	name := proofFunc.FindStringSubmatch(code)
	if name == nil || !strings.Contains(code, "package ") {
		return ProofTest{}, false
	}
	k := 0
	if n := find(proofNumber); n != "" {
		k, _ = strconv.Atoi(n) //nolint:errcheck // the pattern holds only digits
	} else if len(files) == 1 {
		k = 1
	}
	if k < 1 || k > len(files) {
		return ProofTest{}, false
	}
	file := find(proofFile)
	if file == "" {
		file = filepath.Join(filepath.Dir(files[k-1]), "codeforge_proof_"+strconv.Itoa(k)+"_test.go")
	}
	file = filepath.ToSlash(filepath.Clean(file))
	if filepath.IsAbs(file) || slices.Contains(strings.Split(file, "/"), "..") {
		return ProofTest{}, false
	}
	return ProofTest{Finding: k, File: file, Name: name[1], Code: code}, true
}

// leadingComments is the comment lines a block opens with, before its package clause.
func leadingComments(code string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(code, "\n") {
		l := strings.TrimSpace(line)
		if l != "" && !strings.HasPrefix(l, "//") {
			break
		}
		b.WriteString(l + "\n")
	}
	return b.String()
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
func runProof(ctx context.Context, run GoRunner, tree, scratch string, t ProofTest) (outcome testOutcome, output, failure string) {
	src := filepath.Join(scratch, strconv.Itoa(t.Finding)+"_"+t.Name+".go")
	if err := os.WriteFile(src, []byte(t.Code), cacheFilePerm); err != nil {
		return testUnusable, err.Error(), ""
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(tree, t.File): src}})
	if err != nil {
		return testUnusable, err.Error(), ""
	}
	ov := filepath.Join(scratch, "overlay-"+strconv.Itoa(t.Finding)+"-"+filepath.Base(tree)+".json")
	if err := os.WriteFile(ov, overlay, cacheFilePerm); err != nil {
		return testUnusable, err.Error(), ""
	}
	ctx, cancel := context.WithTimeout(ctx, proofTimeout)
	defer cancel()
	// The toolchain is left to go: one the module asks for and go already downloaded runs with the proxy off. Pinning the
	// installed one (GOTOOLCHAIN=local) made every proof fail in a module that needs a newer go.
	pkg := "./" + filepath.ToSlash(filepath.Dir(t.File))
	out, err := run(ctx, tree, []string{"TMPDIR=" + scratch, "GOTMPDIR=" + scratch, "GOPROXY=off", "GOFLAGS=-mod=mod"},
		"test", "-overlay", ov, "-count=1", "-run", "^"+t.Name+"$", pkg)
	o := outcomeOf(string(out), err, t.Name)
	if o == testFails {
		// The failure itself, not the end of the output, which is go test's summary lines. Its one line is read from the
		// whole output, so a long log before the assertion cannot cut it off.
		return o, failureText(string(out)), failureLine(string(out))
	}
	return o, tail(string(out)), ""
}

// failureText is the part of a failing run that says why: from the first reported failure, a few lines.
func failureText(out string) string {
	const shown = 600
	if i := strings.Index(out, "--- FAIL"); i >= 0 {
		out = out[i:]
	}
	return text.Cut(out, shown)
}

var (
	assertMessage = regexp.MustCompile(`(?m)^\s*Messages:\s*(.+)$`)
	assertError   = regexp.MustCompile(`(?m)^\s*Error:\s*(.+)$`)
	testLog       = regexp.MustCompile(`(?m)^\s*\S+_test\.go:\d+: (.+)$`)
	panicLine     = regexp.MustCompile(`(?m)^panic: (.+)$`)
)

// failureLine is the one line of a test failure that says what went wrong: a panic, the assertion's message, the
// assertion's error, or the test's own log line, in that order.
func failureLine(out string) string {
	for _, re := range []*regexp.Regexp{panicLine, assertMessage, assertError, testLog} {
		if m := re.FindStringSubmatch(out); m != nil {
			return printableLine(m[1])
		}
	}
	return ""
}

// maxFailureLine bounds the test's report in a finding; it is text a model's test printed, so it is also cleaned.
const maxFailureLine = 200

// printableLine keeps printable text on one line: a test's output must not move the terminal or forge more lines.
func printableLine(s string) string {
	s = strings.Map(func(r rune) rune {
		// Control characters move the terminal; format characters such as bidi overrides reorder what is shown.
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	return text.Cut(strings.Join(strings.Fields(s), " "), maxFailureLine)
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
