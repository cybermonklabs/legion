package goingrun

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// The keys of what a run stores rest on its shape: from store.GoingRunShapeWithSources on, the database takes a run's row
// to name every project that the run has read. The change that notes them raises Shape and turns this test around.
func TestNoRunSaysThatItsSourcesAreNoted(t *testing.T) {
	if Shape >= store.GoingRunShapeWithSources {
		t.Errorf("a new run has shape %d, which says that its sources are noted, and no server notes them yet: "+
			"note them, or raise store.GoingRunShapeWithSources with a migration that renders its stamps again", Shape)
	}
}
