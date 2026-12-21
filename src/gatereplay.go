package src

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/codeliter/codeforge/src/config"
	"github.com/codeliter/codeforge/src/guard"
	"github.com/codeliter/codeforge/src/review"
)

var (
	errReplayTree    = errors.New("gate: the tree changed since the recorded run; a replay needs the same files")
	errReplayDiffers = errors.New("gate: the replay reached a different result than the recorded run")
)

func gateRecords(home string) review.GateRecords {
	return review.GateRecords{Dir: filepath.Join(config.Dir(home), "gate-records")}
}

// saveGateRecord keeps the run for later reading or replay. A failure only loses the record, never the gate's result.
func saveGateRecord(home string, w io.Writer, rec review.GateRecord) {
	store := gateRecords(home)
	store.Prune(time.Now())
	path, err := store.Save(rec)
	if err != nil {
		fmt.Fprintln(w, "codeforge gate: could not record this run:", err)
		return
	}
	fmt.Fprintf(w, "codeforge gate: recorded in %s; `codeforge gate --replay last` runs it again on the same answers\n", path)
}

// runGateReplay runs a recorded gate run again: the same brief, the reviewers' recorded answers in place of the models,
// and the same settling, proving and repository tests on the same tree. No model is called, nothing is cached, and no
// round or pass is recorded. It says whether the blocking findings came out as recorded.
func runGateReplay(ctx context.Context, home, path string, w io.Writer) error {
	wd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("finding working directory: %w", err)
	}
	repo, err := guard.RepoRoot(ctx, wd)
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	// "last" is this repository's newest record, so a replay needs no path into codeforge's own state.
	if path == "last" {
		if path, err = gateRecords(home).Last(repo); err != nil {
			return fmt.Errorf("gate: %w", err)
		}
	}
	rec, err := review.LoadGateRecord(path)
	if err != nil {
		return err //nolint:wrapcheck // it names the file
	}
	if tree, err := guard.TreeID(ctx, repo); err != nil || tree != rec.Tree || repo != rec.Repo {
		return fmt.Errorf("%w (recorded %s in %s)", errReplayTree, rec.Tree, rec.Repo)
	}
	scratch, err := os.MkdirTemp("", "codeforge-replay-")
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	defer os.RemoveAll(scratch)
	opts, err := rec.ReplayOptions(scratch, time.Now())
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}

	if rec.Prev != nil {
		opts.Late = review.LateSince(*rec.Prev, repo, rec.Files)
	}

	end := time.Now().Add(review.HardLimit)
	ctx, cancel := context.WithDeadline(review.WithDeadline(ctx, end), end)
	defer cancel()
	fmt.Fprintf(w, "codeforge gate: replaying the run of %s (%s tier, %s): %d recorded answers\n",
		rec.At.Format(time.DateTime), rec.Tier, rec.Engine, len(rec.Calls)+len(rec.Hits))
	res, err := gatePanel(ctx, ctx, w, repo, rec.Base, rec.Diff, rec.Brief, rec.Replayers(), opts)
	if err == nil {
		local, lerr := review.LoadLocal(ctx, review.ExecRunner{})
		if lerr == nil {
			res.Blocking, _, _ = review.SetAside(res.Blocking, gateAccepted(home).Load(review.RoundKey(repo, local.Branch, local.Base), time.Now()))
		}
		fs, verr := review.Verify(ctx, review.ExecRunner{}, repo, rec.Files)
		if verr != nil {
			fmt.Fprintf(w, "codeforge gate: %v\n", verr)
		}
		res.Blocking = append(res.Blocking, fs...)
	}
	report(ctx, w, repo, res)
	passed := err == nil && res.Passed()
	if passed == rec.Passed && sameBlocking(res.Blocking, rec.Blocked) {
		fmt.Fprintf(w, "codeforge gate: replay matches the recorded run: %s, %d blocking finding(s)\n", verdictWord(passed), len(res.Blocking))
		return nil
	}
	fmt.Fprintf(w, "codeforge gate: recorded %s with %d blocking finding(s); the replay %s with %d\n",
		verdictWord(rec.Passed), len(rec.Blocked), verdictWord(passed), len(res.Blocking))
	return errReplayDiffers
}

func verdictWord(passed bool) string {
	if passed {
		return "pass"
	}
	return "fail"
}

// sameBlocking compares two blocking lists whatever their order.
func sameBlocking(a, b []review.Finding) bool {
	key := func(fs []review.Finding) []string {
		out := make([]string, len(fs))
		for i, f := range fs {
			out[i] = fmt.Sprintf("%s:%d %s", f.File, f.Line, f.What)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(key(a), key(b))
}
