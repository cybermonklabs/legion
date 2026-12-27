//go:build spellguard

package pmdoc

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
)

var searchViolations struct {
	sync.Mutex
	recorded []string
}

var pmdocPackage = strings.TrimSuffix(runtime.FuncForPC(reflect.ValueOf(SearchViolations).Pointer()).Name(), ".SearchViolations")

type spellGuard struct {
	guarded bool
}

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

func (u *spellGuard) recordRefusal(err error) {
	if u.guarded {
		return
	}
	u.guarded = true
	recordViolation("a search for spellings ran where its place refused it: "+err.Error(), callers())
}

var exemptCallers = []string{
	"github.com/sjawhar/envoy/internal/dispatch/docs.renderStoredFold",
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest.HistoryBelowDecodeCap",
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/newerversion.StoreNewerVersion",
}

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
