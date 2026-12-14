//nolint:tagliatelle // Keys read by scripts/gate-cost.sh.
package src

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/codeliter/codeforge/src/effort"
)

// gateUsageEnv names a file that receives one JSON line per gate run, for comparing cost between versions.
const (
	gateUsageEnv  = "CODEFORGE_GATE_USAGE"
	usageFilePerm = 0o600
)

// gateUsage tallies what the judges and reviewers of one gate run spent, as the engine reports it.
type gateUsage struct {
	mu    sync.Mutex
	calls []effort.Usage
}

func (g *gateUsage) add(u effort.Usage) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, u)
}

type usageTotals struct {
	Calls      int     `json:"Calls"`
	Input      int     `json:"Input"`
	Output     int     `json:"Output"`
	CacheRead  int     `json:"CacheRead"`
	CacheWrite int     `json:"CacheWrite"`
	Steps      int     `json:"Steps"`
	Cost       float64 `json:"Cost"`
	Reasoning  int     `json:"Reasoning"`
	// Models counts calls per model, so a record shows which models it actually paid for.
	Models map[string]int `json:"Models"`
}

func (g *gateUsage) totals() usageTotals {
	g.mu.Lock()
	defer g.mu.Unlock()
	var t usageTotals
	t.Models = map[string]int{}
	for _, u := range g.calls {
		t.Calls++
		t.Input += u.Input
		t.Output += u.Output
		t.CacheRead += u.CacheRead
		t.CacheWrite += u.CacheWrite
		t.Steps += u.Steps
		t.Cost += u.Cost
		t.Reasoning += u.Reasoning
		t.Models[u.Model]++
	}
	return t
}

func (t usageTotals) String() string {
	reasoning := ""
	if t.Reasoning > 0 {
		reasoning = fmt.Sprintf(" (%d of them reasoning)", t.Reasoning)
	}
	return fmt.Sprintf("%d model calls, %d steps, %d input + %d cached-read + %d output tokens%s, cost %.4f",
		t.Calls, t.Steps, t.Input, t.CacheRead, t.Output, reasoning, t.Cost)
}

// resolved returns, for each model name asked for, the model the engine reported answering last.
func (g *gateUsage) resolved() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]string{}
	for _, u := range g.calls {
		if u.Resolved != "" {
			out[u.Model] = u.Resolved
		}
	}
	return out
}

type gateRecord struct {
	At       time.Time      `json:"at"`
	Tier     string         `json:"tier"`
	Models   []string       `json:"models"`
	Files    int            `json:"files"`
	Brief    int            `json:"briefBytes"`
	Elapsed  float64        `json:"elapsedSeconds"`
	Passed   bool           `json:"passed"`
	Blocking int            `json:"blocking"`
	FollowUp bool           `json:"followUp"`
	Totals   usageTotals    `json:"totals"`
	Calls    []effort.Usage `json:"calls"`
}

// record appends the run to the file named by CODEFORGE_GATE_USAGE. A failure only loses a measurement.
func (g *gateUsage) record(r gateRecord) {
	path := os.Getenv(gateUsageEnv)
	if path == "" {
		return
	}
	g.mu.Lock()
	r.Calls = append([]effort.Usage(nil), g.calls...)
	g.mu.Unlock()
	r.Totals = g.totals()

	data, err := json.Marshal(r)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, usageFilePerm)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n')) //nolint:errcheck // a lost line only loses a measurement
}
