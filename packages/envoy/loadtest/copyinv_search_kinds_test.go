package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The census counts every kind the coverage report counts, by the server's own lists: its window
// kinds are the window kinds of embedqueue's coverage pass, and its kinds are the kinds of the
// report's body. A kind the server counts and the census does not, or one the census counts and the
// server no longer has, fails by name.
func TestTheCensusCountsEverySearchCoverageKind(t *testing.T) {
	t.Parallel()
	sameKinds(t, "copySearchWindowKinds", copySearchWindowKinds, "embedqueue.WindowCoverageKinds", embedqueue.WindowCoverageKinds())
	var report []string
	body := reflect.TypeFor[model.SearchCoverageKinds]()
	for i := range body.NumField() {
		name, _, _ := strings.Cut(body.Field(i).Tag.Get("json"), ",")
		report = append(report, name)
	}
	sameKinds(t, "copySearchCoverageKinds", copySearchCoverageKinds, "model.SearchCoverageKinds", report)
}

// sameKinds fails the test naming each kind of theirs that ours lacks and each kind of ours that
// theirs lacks.
func sameKinds(t *testing.T, oursName string, ours []string, theirsName string, theirs []string) {
	t.Helper()
	if len(theirs) == 0 {
		t.Fatalf("UNKNOWN: %s names no kind", theirsName)
	}
	held := map[string]bool{}
	for _, kind := range ours {
		held[kind] = true
	}
	for _, kind := range theirs {
		if !held[kind] {
			t.Errorf("%s lacks %q, a kind of %s: the census counts none of it", oursName, kind, theirsName)
		}
		delete(held, kind)
	}
	for _, kind := range ours {
		if held[kind] {
			t.Errorf("%s holds %q, which %s does not: the server counts no such kind", oursName, kind, theirsName)
		}
	}
}
