// Package phase is Homebrew::PhaseTimings: with HOMEBREW_PHASE_TIMINGS set to
// a path, brew records how long each phase of a command took (in
// microseconds since the process started) and writes them there as JSON on
// exit. `brew benchmark` reads them.
//
// mise-brew's phases are its own; the work mise does for it (downloading,
// pouring and linking during `mise bootstrap packages`) is one "mise" phase.
package phase

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type event struct {
	Phase    string `json:"phase"`
	Start    int64  `json:"start"`
	Duration int64  `json:"duration"`
	ThreadID int    `json:"thread_id"`
	Detail   string `json:"detail,omitempty"`
}

var (
	processStart = time.Now()
	mu           sync.Mutex
	output       string
	command      []string
	events       []event
)

// Start reads (and removes, so child processes don't inherit it)
// HOMEBREW_PHASE_TIMINGS and records the startup phase.
func Start(argv []string) {
	p := os.Getenv("HOMEBREW_PHASE_TIMINGS")
	if p == "" {
		return
	}
	_ = os.Unsetenv("HOMEBREW_PHASE_TIMINGS")
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	output = p
	command = append([]string{}, argv...)
	Record("startup", processStart, "")
}

// Enabled reports whether phases are being recorded.
func Enabled() bool { return output != "" }

// Record adds a phase that started at started and ends now.
func Record(name string, started time.Time, detail string) {
	if output == "" {
		return
	}
	e := event{Phase: name, Start: started.Sub(processStart).Microseconds(),
		Duration: time.Since(started).Microseconds(), ThreadID: 1, Detail: detail}
	mu.Lock()
	events = append(events, e)
	mu.Unlock()
}

// Measure runs fn as the named phase.
func Measure(name, detail string, fn func()) {
	if output == "" {
		fn()
		return
	}
	started := time.Now()
	defer Record(name, started, detail)
	fn()
}

// Begin starts a phase; call the returned function when it ends.
func Begin(name, detail string) func() {
	if output == "" {
		return func() {}
	}
	started := time.Now()
	return func() { Record(name, started, detail) }
}

// Write is PhaseTimings.write!.
func Write() {
	if output == "" {
		return
	}
	mu.Lock()
	evs := append([]event{}, events...)
	mu.Unlock()
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].Start < evs[j].Start })
	if evs == nil {
		evs = []event{}
	}
	b, _ := json.MarshalIndent(map[string]any{
		"schema_version": 1, "time_unit": "microseconds", "command": command, "events": evs,
	}, "", "  ")
	_ = os.MkdirAll(filepath.Dir(output), 0o755)
	_ = os.WriteFile(output, append(b, '\n'), 0o644)
}
