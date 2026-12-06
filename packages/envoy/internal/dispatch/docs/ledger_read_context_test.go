package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// ReadContext carries the rows this ledger has queued to the reads made under it. A route hands
// the helpers that index what it writes whatever context it holds - the request's - so each of
// them derives its reading context from the ledger it was handed, and that context is the only
// thing that shows a read the rows this transaction has queued and not written yet
// (refs.Pending). The same read under the context the route holds answers from the stored rows
// alone, which is what a reader that trusted the context it was passed would see.
func TestLedgerReadContextResolvesARowTheLedgerHasOnlyQueued(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	tx, ledger := joinProbe(t, service)
	const id = "4a7f3b22-0f1c-4a6b-9a1e-2b7c8d9e0f11"
	const key, address = "LEDGER-7/notes", "dispatch://LEDGER-7/artifact/notes"
	ledger.RegisterPendingArtifact(id, refs.DocumentAddress{RefKey: key, Ref: address})
	counted := func(ctx context.Context) []model.ChangedReference {
		t.Helper()
		changes, err := refs.CountedChanges(ctx, tx, []refs.Target{{Kind: "artifact", ID: key}})
		if err != nil {
			t.Fatal(err)
		}
		return changes.Targets
	}
	if got := counted(t.Context()); len(got) != 0 {
		t.Fatalf("a read under the route's own context resolved %+v, want nothing: the row is only queued", got)
	}
	got := counted(ledger.ReadContext(t.Context()))
	want := model.ChangedReference{Kind: "artifact", ID: id, Ref: address}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("a read under ReadContext resolved %+v, want the queued artifact %+v", got, want)
	}
}
