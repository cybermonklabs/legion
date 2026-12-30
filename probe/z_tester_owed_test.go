package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// zWindowOwed runs the block-index reconciliation until nothing is owed a window. Past ten passes
// it says what each pass still finds, so that an owner that never settles can be told from many.
func zWindowOwed(t *testing.T, deps Deps, database *store.Store) {
	t.Helper()
	service, ok := documentServiceOf(deps.Docs)
	if !ok {
		t.Fatal("the test server holds no document service to run the block-index tick with")
	}
	var last map[string][]string
	for pass := 1; pass <= 60; pass++ {
		owed := map[string][]string{}
		documents, err := refs.DocumentsOwedWindows(t.Context(), database.Pool, "", 500)
		if err != nil {
			t.Fatal(err)
		}
		owed["document"] = documents
		for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
			items, err := refs.ItemsOwedWindows(t.Context(), database.Pool, kind, "", 500)
			if err != nil {
				t.Fatal(err)
			}
			owed[string(kind)] = items
		}
		tick, err := service.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("one pass of the block-index reconciliation: %v", err)
		}
		if tick.Windows == 0 {
			if pass > 10 {
				t.Logf("OWED settled in pass %d", pass)
			}
			return
		}
		last = owed
		if pass >= 8 {
			t.Logf("OWED pass %d windowed %d, owed before it: documents %d %.120v, comments %d, messages %d, asks %d", pass, tick.Windows,
				len(owed["document"]), owed["document"], len(owed["comment"]), len(owed["message"]), len(owed["ask"]))
		}
	}
	t.Fatalf("OWED sixty passes did not settle: %.600v", last)
}
