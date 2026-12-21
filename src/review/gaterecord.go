package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// A gate run's reviewers are models, so the same change can be reviewed differently next time. A Record keeps what
// they were asked and what they answered, so the run can be read again later or replayed exactly: the same answers
// go through the same jury, settling and proving, and the tests run again on the same tree.

// Call is one model call of a gate run: who answered, what kind of call it was, which prompt (by hash) and what came back.
type Call struct {
	Reviewer string `json:"reviewer"`
	Kind     string `json:"kind"`
	Prompt   string `json:"prompt"`
	Output   string `json:"output"`
	Err      string `json:"err,omitempty"`
	// EngineErr marks an error the engine itself raised, which the jury retries; replay keeps the distinction.
	EngineErr bool `json:"engine_err,omitempty"`
}

const (
	callReview = "review"
	callAsk    = "ask"
)

// GateRecord is one gate run as it happened: its inputs and every model call, in the order they finished.
type GateRecord struct {
	At     time.Time `json:"at"`
	Repo   string    `json:"repo"`
	Tree   string    `json:"tree"`
	Base   string    `json:"base"`
	Tier   string    `json:"tier"`
	Models []string  `json:"models"`
	Engine string    `json:"engine"`
	Brief  string    `json:"brief"`
	Diff   string    `json:"diff"`
	// Resolved is the model that really answered for each name asked for, when the engine reported it.
	Resolved map[string]string `json:"resolved,omitempty"`
	Files    []string          `json:"files"`
	Calls    []Call            `json:"calls"`
	// Hits are the answers the run took from the verdict cache instead of asking, by the name they were cached under.
	Hits    map[string]Verdict `json:"hits,omitempty"`
	Passed  bool               `json:"passed"`
	Blocked []Finding          `json:"blocking"`
	// Prev is the failed round this run followed, which decides what was late; nil for a first round.
	Prev *Round `json:"prev,omitempty"`
}

// LateSince is the JuryOptions.Late of a run that followed prev, on the files in repo as they are now.
func LateSince(prev Round, repo string, files []string) func(Finding) bool {
	now := FileLines(repo, files)
	return func(f Finding) bool { return prev.Late(now, f) }
}

// Recorder collects the calls of one run; Wrap puts it between the run and each reviewer.
type Recorder struct {
	mu    sync.Mutex
	calls []Call
	hits  map[string]Verdict
}

// Hit records an answer taken from the verdict cache; it is JuryOptions.OnHit.
func (r *Recorder) Hit(name string, v Verdict) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hits == nil {
		r.hits = map[string]Verdict{}
	}
	r.hits[name] = v
}

// Hits returns the cache hits recorded so far.
func (r *Recorder) Hits() map[string]Verdict {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.hits)
}

// Wrap returns rv with every call it answers recorded.
func (r *Recorder) Wrap(rv Reviewer) Reviewer {
	return recorded{inner: rv, rec: r}
}

// Calls returns the calls recorded so far.
func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Call(nil), r.calls...)
}

func (r *Recorder) add(name, kind, prompt, out string, err error) {
	c := Call{Reviewer: name, Kind: kind, Prompt: CacheKey(prompt), Output: out}
	if err != nil {
		c.Err, c.EngineErr = err.Error(), errors.Is(err, errEmpryoRun)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c)
}

type recorded struct {
	inner Reviewer
	rec   *Recorder
}

func (r recorded) Name() string { return r.inner.Name() }

func (r recorded) Review(ctx context.Context, brief string) (string, error) {
	out, err := r.inner.Review(ctx, brief)
	r.rec.add(r.inner.Name(), callReview, brief, out, err)
	return out, err
}

func (r recorded) Ask(ctx context.Context, prompt string) (string, error) {
	ask, ok := r.inner.(Asker)
	if !ok {
		return "", fmt.Errorf("%w: %s cannot answer a prompt", errNotRecorded, r.inner.Name())
	}
	out, err := ask.Ask(ctx, prompt)
	r.rec.add(r.inner.Name(), callAsk, prompt, out, err)
	return out, err
}

// ReplayOptions are the JuryOptions of a replay: a cache in dir holding exactly the answers the run took from its
// cache, under the names it asked for them by, so the jury, settling and proving take the same ones again.
func (rec GateRecord) ReplayOptions(dir string, now time.Time) (JuryOptions, error) {
	c := &Cache{Dir: dir}
	key := func(name string) string { return CacheKey("replay", name) }
	for name, v := range rec.Hits {
		if err := c.Put(key(name), v, now); err != nil {
			return JuryOptions{}, err
		}
	}
	return JuryOptions{Cache: c, CacheKey: key, Now: now}, nil
}

// errNotRecorded is a replayed call the original run never made; it is no engine error, so nothing retries it.
var errNotRecorded = errors.New("review: this call was not made in the recorded run")

// Replayers returns one reviewer per model of the record, answering every call from the record: a call is matched by
// reviewer, kind and prompt, and each recorded answer is used once, in the order it was recorded.
func (rec GateRecord) Replayers() []Reviewer {
	src := &replaySource{calls: rec.Calls, used: make([]bool, len(rec.Calls))}
	out := make([]Reviewer, len(rec.Models))
	for i, m := range rec.Models {
		out[i] = replayed{name: m, src: src}
	}
	return out
}

type replaySource struct {
	mu    sync.Mutex
	calls []Call
	used  []bool
}

func (s *replaySource) take(name, kind, prompt string) (string, error) {
	key := CacheKey(prompt)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.calls {
		if s.used[i] || c.Reviewer != name || c.Kind != kind || c.Prompt != key {
			continue
		}
		s.used[i] = true
		switch {
		case c.Err == "":
			return c.Output, nil
		case c.EngineErr:
			return c.Output, fmt.Errorf("%w: %s", errEmpryoRun, c.Err)
		default:
			return c.Output, errors.New(c.Err) //nolint:err113 // the recorded error, as it was
		}
	}
	return "", fmt.Errorf("%w: %s %s", errNotRecorded, name, kind)
}

type replayed struct {
	name string
	src  *replaySource
}

func (r replayed) Name() string { return r.name }

func (r replayed) Review(_ context.Context, brief string) (string, error) {
	return r.src.take(r.name, callReview, brief)
}

func (r replayed) Ask(_ context.Context, prompt string) (string, error) {
	return r.src.take(r.name, callAsk, prompt)
}

// GateRecords keeps gate runs on disk, one file a run, for as long as cacheTTL.
type GateRecords struct {
	Dir string
}

// Save writes rec and returns its path.
func (r GateRecords) Save(rec GateRecord) (string, error) {
	name := rec.At.UTC().Format("20060102T150405.000Z") + "-" + CacheKey(rec.Repo, rec.Tree)[:12] + ".json"
	path := filepath.Join(r.Dir, name)
	if err := writeJSON(r.Dir, path, "gate record", rec); err != nil {
		return "", err
	}
	return path, nil
}

// Prune drops records older than cacheTTL.
func (r GateRecords) Prune(now time.Time) {
	Cache(r).Prune(now)
}

// ErrNoGateRecord is a replay of "last" where this repository has no recorded run.
var ErrNoGateRecord = errors.New("no recorded gate run for this repository; run codeforge gate first")

// Last is the path of repo's newest record. Names start with the run's time, so the newest sorts last.
func (r GateRecords) Last(repo string) (string, error) {
	entries, err := os.ReadDir(r.Dir)
	if err != nil {
		return "", ErrNoGateRecord
	}
	for i := len(entries) - 1; i >= 0; i-- {
		path := filepath.Join(r.Dir, entries[i].Name())
		if rec, err := LoadGateRecord(path); err == nil && rec.Repo == repo {
			return path, nil
		}
	}
	return "", ErrNoGateRecord
}

// LoadGateRecord reads a record written by Save.
func LoadGateRecord(path string) (GateRecord, error) {
	var rec GateRecord
	data, err := os.ReadFile(path)
	if err != nil {
		return rec, fmt.Errorf("reading gate record: %w", err)
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, fmt.Errorf("decoding gate record %s: %w", path, err)
	}
	return rec, nil
}
