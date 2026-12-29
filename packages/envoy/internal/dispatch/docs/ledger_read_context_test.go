package docs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func TestLedgerReadContextResolvesARowTheLedgerHasOnlyQueued(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	_, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	ledger.RegisterPendingIssue("LEDGER-7")
	mentions := func(ctx context.Context) []text.Located {
		reader := refs.NewReader(ctx, tx, model.Actor{}, "comment", "4a7f3b22-0f1c-4a6b-9a1e-2b7c8d9e0f11", service.origins)
		return reader.Mentions("LEDGER-7 is where this lands")
	}
	if located := mentions(context.Background()); len(located) != 0 {
		t.Fatalf("a read under the route's own context resolved %+v, want nothing: the row is only queued", located)
	}
	located := mentions(ledger.ReadContext(context.Background()))
	want := text.Ref{Kind: "issue", IssueKey: "LEDGER-7", ID: "LEDGER-7"}
	if len(located) != 1 || located[0].Ref != want {
		t.Fatalf("a read under ReadContext resolved %+v, want the queued issue %+v", located, want)
	}
}
