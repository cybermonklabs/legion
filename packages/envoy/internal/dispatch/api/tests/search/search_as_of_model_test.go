//go:build testhooks

package search_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// At a cut the meaning arms read only the windows of the query embedder's model
// (searchAsOfWindows), since a vector another model wrote lives in another space. The question
// whose window another model wrote is nearer the query than the other question's and otherwise
// eligible, unchanged since the cut and embedded before it, so its model alone keeps it out of the
// answer. The control records the same window under the query embedder's model and finds it first
// at the same cut.
func TestAPastTimeMeaningSearchSkipsAWindowOfAnotherModel(t *testing.T) {
	t.Parallel()
	testserver.WithMeaningVectorArms(t, aPastTimeMeaningSearchSkipsAWindowOfAnotherModel)
}

func aPastTimeMeaningSearchSkipsAWindowOfAnotherModel(t *testing.T, options testserver.TestServerOptions) {
	w := newSearchAtCutWorldWith(t, options, "ASMO", "Chart the reef", "The reef survey.")
	own := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the buoy line need new floats?")
	foreign := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the anchor chain need fresh shackles?")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+own, apitest.AngledVector(0.85, 2))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+foreign, apitest.AngledVector(0.95, 3))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	const otherModel = "azure:other.example/embed-v-4-0"
	setModel := func(identity string) {
		t.Helper()
		tag, err := w.database.Pool.Exec(t.Context(), `
			update embeddings set model = $1
			 where kind = 'ask_part' and split_part(id, '#', 1) = $2 and embedding is not null`,
			identity, "ask/"+foreign)
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("record the embedded windows of the question %s under %q: %v (rows %d)", foreign, identity, err, tag.RowsAffected())
		}
	}
	setModel(otherModel)
	cut := w.Cut(t)
	w.Fill(t, cut)

	at := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut is degraded (%s): its meaning arms did not run", at.Degraded)
	}
	if at.hit("ask", own) == nil {
		t.Errorf("the meaning search at the cut misses the question whose window the query embedder's model wrote: %+v", at.Results)
	}
	if at.hit("ask", foreign) != nil {
		t.Errorf("the meaning search at the cut finds the question %s by a window %q wrote, not the query embedder's %q: %+v",
			foreign, otherModel, w.embedder.Identity(), at.Results)
	}

	setModel(w.embedder.Identity())
	again := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if len(again.Results) == 0 || again.Results[0].Kind != "ask" || again.Results[0].ID != foreign || again.hit("ask", own) == nil {
		t.Fatalf("the meaning search at the cut answers %+v, want the question %s (0.95) first and the question %s (0.85) once both windows carry the query embedder's model",
			again.Results, foreign, own)
	}
}
