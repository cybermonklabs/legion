//go:build testhooks

package events

import (
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"weak"
)

// MadeHorizon is one horizon NewHorizon made in this process that is still alive: the horizon,
// DB, the HorizonDB NewHorizon was given, which the horizon observes the event log through for its
// whole life, and Site, the file and line of NewHorizon's caller, with the file named relative to
// packages/envoy/internal/dispatch (docs/decision_step.go:111). The test reset hook reads it to
// check that it reset every horizon made on its server's store, and names one it left by its Site.
type MadeHorizon struct {
	Horizon *Horizon
	DB      HorizonDB
	Site    string
}

// made holds what recordMadeHorizon recorded, oldest first: each horizon through a weak pointer,
// so the record keeps none alive, and its creation site. The DB of each is read from the horizon
// itself (h.db), which NewHorizon sets and nothing changes, so the record holds no reference to
// the database either, nor to anything a test's HorizonDB holds. mu guards horizons.
var made struct {
	mu       sync.Mutex
	horizons []madeHorizon
}

// madeHorizon is one entry of made.
type madeHorizon struct {
	horizon weak.Pointer[Horizon]
	site    string
}

// dispatchDir is the directory of packages/envoy/internal/dispatch as the compiler named this
// file's, absolute or, under -trimpath, under the module path: a Site is named relative to it.
var dispatchDir = func() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	return filepath.Dir(filepath.Dir(file))
}()

// recordMadeHorizon records h, which NewHorizon has just made, with the file and line of
// NewHorizon's caller. It drops the entries of horizons that have since been collected, so the
// record grows only with the horizons still alive.
func recordMadeHorizon(h *Horizon) {
	site := "unknown"
	// 0 is this function, 1 NewHorizon, 2 the caller of NewHorizon.
	if _, file, line, ok := runtime.Caller(2); ok {
		site = siteOf(file, line)
	}
	made.mu.Lock()
	defer made.mu.Unlock()
	made.horizons = slices.DeleteFunc(made.horizons, func(m madeHorizon) bool { return m.horizon.Value() == nil })
	made.horizons = append(made.horizons, madeHorizon{horizon: weak.Make(h), site: site})
}

// siteOf names file and line as a Site: file relative to packages/envoy/internal/dispatch, or the
// whole of file when it cannot be named relative to it.
func siteOf(file string, line int) string {
	if rel, err := filepath.Rel(dispatchDir, file); err == nil && dispatchDir != "" {
		file = filepath.ToSlash(rel)
	}
	return file + ":" + strconv.Itoa(line)
}

// MadeHorizons returns every horizon NewHorizon has made in this process that is still alive, in
// the order NewHorizon made them, each with the HorizonDB it was given and its creation site. A
// horizon nothing else holds is gone from the list once a collection has reclaimed it: the record
// holds each through a weak pointer and keeps none alive. The slice it returns holds each horizon
// it lists, so a caller that keeps the slice keeps them alive.
func MadeHorizons() []MadeHorizon {
	made.mu.Lock()
	defer made.mu.Unlock()
	var alive []MadeHorizon
	for _, m := range made.horizons {
		if h := m.horizon.Value(); h != nil {
			alive = append(alive, MadeHorizon{Horizon: h, DB: h.db, Site: m.site})
		}
	}
	return alive
}
