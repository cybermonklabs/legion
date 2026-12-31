package goingrun

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The keys of what a run stores rest on its shape: from store.GoingRunShapeWithSources on, the database takes a run's row
// to name every project that the run has read. A lower shape leaves the steps, the frames and the plans of a run without
// keys, so nobody but its person's own server reads them.
func TestANewRunSaysThatItsSourcesAreNoted(t *testing.T) {
	if Shape < store.GoingRunShapeWithSources {
		t.Errorf("a new run has shape %d, want at least %d, the first whose sources are noted", Shape, store.GoingRunShapeWithSources)
	}
}
