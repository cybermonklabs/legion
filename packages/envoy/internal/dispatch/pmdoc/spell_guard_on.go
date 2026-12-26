//go:build spellguard

package pmdoc

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
)

// The path-wide check of the spellguard build: each search for spellings that runs with no place,
// or whose place's hook (Place.Searching) refuses it, is recorded with the stack that started it,
// once for each spelling or render, until SearchViolations reads it. A test build of the server's
// packages fails on any.

var searchViolations struct {
	sync.Mutex
	recorded []string
}

// pmdocPackage is this package's import path, as a frame's function names it.
var pmdocPackage = strings.TrimSuffix(runtime.FuncForPC(reflect.ValueOf(SearchViolations).Pointer()).Name(), ".SearchViolations")

// spellGuard is a search's state in the path-wide check: guarded is whether the check recorded
// this search already, so that it is recorded once.
type spellGuard struct {
	guarded bool
}

// guardWithoutPlace records a search that runs with no place, unless the nearest caller outside
// this package's own non-test files is a test's, whose render builds its expected text (a frame in
// a _test.go file), or a caller that is no server code (exemptCaller).
func (u *spellGuard) guardWithoutPlace() {
	if u.guarded {
		return
	}
	u.guarded = true
	frames := callers()
	for _, frame := range frames {
		if strings.HasPrefix(frame.Function, pmdocPackage+".") && !strings.HasSuffix(frame.File, "_test.go") {
			continue
		}
		if strings.HasSuffix(frame.File, "_test.go") || exemptCaller(frame.Function) {
			return
		}
		break
	}
	recordViolation("a search for spellings ran with no place", frames)
}

// recordRefusal records the refusal of a search by its place's hook.
func (u *spellGuard) recordRefusal(err error) {
	if u.guarded {
		return
	}
	u.guarded = true
	recordViolation("a search for spellings ran where its place refused it: "+err.Error(), callers())
}

// exemptCallers is each caller outside the tests that searches with no place and is no server code,
// of those a test build of the server's packages reaches, the only builds that read the record:
// the stored-order check of an operator's command (cmd/dispatch storedorder), and two fixtures of
// docs' tests. docs' table of the renderer's callers (renderer_callers_test.go) exempts each too.
var exemptCallers = []string{
	"github.com/sjawhar/envoy/internal/dispatch/docs.renderStoredFold",
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest.HistoryBelowDecodeCap",
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/newerversion.StoreNewerVersion",
}

// exemptCaller reports whether function, a frame's, is one of exemptCallers or a closure inside one.
func exemptCaller(function string) bool {
	for _, exempt := range exemptCallers {
		if function == exempt || strings.HasPrefix(function, exempt+".func") {
			return true
		}
	}
	return false
}

func callers() []runtime.Frame {
	pcs := make([]uintptr, 256)
	walk := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var frames []runtime.Frame
	for {
		frame, more := walk.Next()
		frames = append(frames, frame)
		if !more {
			return frames
		}
	}
}

func recordViolation(what string, frames []runtime.Frame) {
	var record strings.Builder
	record.WriteString("pmdoc: " + what + "\n")
	for _, frame := range frames {
		fmt.Fprintf(&record, "%s\n\t%s:%d\n", frame.Function, frame.File, frame.Line)
	}
	searchViolations.Lock()
	defer searchViolations.Unlock()
	searchViolations.recorded = append(searchViolations.recorded, record.String())
}

// SearchViolations returns the searches the spellguard build recorded since the last call, each
// with the stack that started it, and forgets them: each search that ran without a place, or whose
// place's Searching refused it. Outside that build it returns none. A test's own render, which
// builds its expected text, is not recorded, and neither is a caller that is no server code.
func SearchViolations() []string {
	searchViolations.Lock()
	defer searchViolations.Unlock()
	recorded := searchViolations.recorded
	searchViolations.recorded = nil
	return recorded
}
