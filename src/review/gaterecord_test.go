package review

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// gateRun is the gate's pipeline as far as models go: the jury, then settling.
func gateRun(t *testing.T, repo string, reviewers []Reviewer, opts JuryOptions) JuryResult {
	t.Helper()
	res, err := Jury(t.Context(), repo, "brief", reviewers, opts)
	require.NoError(t, err)
	res, _ = Settle(t.Context(), repo, "brief", reviewers, res, opts)
	return res
}

func TestGateRecord_AReplayReachesTheRecordedResult(t *testing.T) {
	repo := repoWith(t)
	var xr, xc, yr, yc int
	live := []Reviewer{
		settleReviewer{"x", []string{blockLine1, pass}, pass, &xr, &xc},
		settleReviewer{"y", []string{pass}, pass, &yr, &yc},
	}
	rec := &Recorder{}
	wrapped := []Reviewer{rec.Wrap(live[0]), rec.Wrap(live[1])}
	first := gateRun(t, repo, wrapped, JuryOptions{OnHit: rec.Hit})
	require.Len(t, first.Doubted, 1, "the lone finding was doubted")

	dir := t.TempDir()
	saved := GateRecord{At: time.Now(), Repo: repo, Tree: "t", Models: []string{"x", "y"}, Brief: "brief", Calls: rec.Calls(), Hits: rec.Hits()}
	path, err := GateRecords{Dir: dir}.Save(saved)
	require.NoError(t, err)
	loaded, err := LoadGateRecord(path)
	require.NoError(t, err)

	opts, err := loaded.ReplayOptions(t.TempDir(), time.Now())
	require.NoError(t, err)
	again := gateRun(t, repo, loaded.Replayers(), opts)
	require.Equal(t, first.Blocking, again.Blocking)
	require.Equal(t, first.Doubted, again.Doubted)
	require.Equal(t, 2, xr, "replaying called no model")
}

func TestGateRecord_CachedAnswersReplayToo(t *testing.T) {
	repo := repoWith(t)
	cache := &Cache{Dir: t.TempDir()}
	key := func(r string) string { return CacheKey("tree", r) }
	block, err := ParseVerdict(blockLine1)
	require.NoError(t, err)
	require.NoError(t, cache.Put(key("x"), block, time.Now()))

	var xr, xc, yr, yc int
	rec := &Recorder{}
	live := []Reviewer{
		rec.Wrap(settleReviewer{"x", []string{"unused", pass}, pass, &xr, &xc}),
		rec.Wrap(settleReviewer{"y", []string{blockLine1}, pass, &yr, &yc}),
	}
	first := gateRun(t, repo, live, JuryOptions{Cache: cache, CacheKey: key, Now: time.Now(), OnHit: rec.Hit})
	require.True(t, first.Votes[0].Cached)

	saved := GateRecord{Models: []string{"x", "y"}, Brief: "brief", Calls: rec.Calls(), Hits: rec.Hits()}
	opts, err := saved.ReplayOptions(t.TempDir(), time.Now())
	require.NoError(t, err)
	again := gateRun(t, repo, saved.Replayers(), opts)
	require.Equal(t, first.Blocking, again.Blocking)
}

func TestGateRecord_ACallTheRunNeverMadeIsNoEngineError(t *testing.T) {
	rs := GateRecord{Models: []string{"x"}}.Replayers()
	_, err := rs[0].Review(context.Background(), "brief")
	require.ErrorIs(t, err, errNotRecorded)
	require.False(t, errors.Is(err, errEmpryoRun), "nothing retries it")
}

func TestGateRecord_EngineErrorsReplayAsEngineErrors(t *testing.T) {
	rec := &Recorder{}
	rec.add("x", callReview, "brief", "", errEmpryoRun)
	rs := GateRecord{Models: []string{"x"}, Calls: rec.Calls()}.Replayers()
	_, err := rs[0].Review(t.Context(), "brief")
	require.ErrorIs(t, err, errEmpryoRun)
}

func TestGateRecords_SaveNamesTheRunAndPrunes(t *testing.T) {
	dir := t.TempDir()
	path, err := GateRecords{Dir: dir}.Save(GateRecord{At: time.Date(2026, 12, 9, 1, 2, 3, 0, time.UTC), Repo: "r", Tree: "t"})
	require.NoError(t, err)
	require.Equal(t, dir, filepath.Dir(path))
	require.Contains(t, filepath.Base(path), "20261209T010203")

	_, err = GateRecords{Dir: dir}.Save(GateRecord{At: time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC), Repo: "other", Tree: "t"})
	require.NoError(t, err)
	last, err := GateRecords{Dir: dir}.Last("r")
	require.NoError(t, err)
	require.Equal(t, path, last, "the newest record of this repository, not of another")
	_, err = GateRecords{Dir: dir}.Last("none")
	require.ErrorIs(t, err, ErrNoGateRecord)
}
