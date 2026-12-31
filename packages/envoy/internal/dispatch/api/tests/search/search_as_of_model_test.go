//go:build testhooks

package search_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/searchcuttest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// At a cut the meaning arms read only the windows of the query embedder's model
// (searchAsOfWindows), since a vector another model wrote lives in another space. The message
// whose window another model wrote is nearer the query than the other message's and otherwise
// eligible, unchanged since the cut and embedded before it, so its model alone keeps it out of the
// answer. The control records the same window under the query embedder's model and finds it first
// at the same cut.
func TestAPastTimeMeaningSearchSkipsAWindowOfAnotherModel(t *testing.T) {
	t.Parallel()
	testserver.WithMeaningVectorArms(t, aPastTimeMeaningSearchSkipsAWindowOfAnotherModel)
}

func aPastTimeMeaningSearchSkipsAWindowOfAnotherModel(t *testing.T, options testserver.TestServerOptions) {
	w := searchcuttest.NewWorldWith(t, options, "ASMO", "Chart the reef", "The reef survey.")
	own := w.Message(t, "The buoy line needs new floats.")
	foreign := w.Message(t, "The anchor chain needs fresh shackles.")
	w.EmbedPost(t, "message", own, apitest.AngledVector(0.85, 2))
	w.EmbedPost(t, "message", foreign, apitest.AngledVector(0.95, 3))
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	const otherModel = "azure:other.example/embed-v-4-0"
	setModel := func(identity string) {
		t.Helper()
		tag, err := w.Database.Pool.Exec(t.Context(), `
			update embeddings set model = $1
			 where kind = 'message_block' and split_part(id, '#', 1) = $2 and embedding is not null`,
			identity, "message/"+foreign)
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("record the embedded windows of the message %s under %q: %v (rows %d)", foreign, identity, err, tag.RowsAffected())
		}
	}
	setModel(otherModel)
	cut := w.Cut(t)
	w.Fill(t, cut)

	at := w.SearchAt(t, meaning(searchcuttest.Query), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut is degraded (%s): its meaning arms did not run", at.Degraded)
	}
	if at.Hit("message", own) == nil {
		t.Errorf("the meaning search at the cut misses the message whose window the query embedder's model wrote: %+v", at.Results)
	}
	if at.Hit("message", foreign) != nil {
		t.Errorf("the meaning search at the cut finds the message %s by a window %q wrote, not the query embedder's %q: %+v",
			foreign, otherModel, w.Embedder.Identity(), at.Results)
	}

	setModel(w.Embedder.Identity())
	again := w.SearchAt(t, meaning(searchcuttest.Query), cut)
	if len(again.Results) == 0 || again.Results[0].Kind != "message" || again.Results[0].ID != foreign || again.Hit("message", own) == nil {
		t.Fatalf("the meaning search at the cut answers %+v, want the message %s (0.95) first and the message %s (0.85) once both windows carry the query embedder's model",
			again.Results, foreign, own)
	}
}
