package docs

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type answeredRows struct{ count atomic.Int64 }

func (*answeredRows) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *answeredRows) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	r.count.Add(data.CommandTag.RowsAffected())
}

func (*answeredRows) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *answeredRows) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.count.Add(data.CommandTag.RowsAffected())
}

func (*answeredRows) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestADeferredVersionDoesNoReadForEachBlockTheIndexHolds(t *testing.T) {
	t.Parallel()
	const paragraphs, most = 400, 100
	ctx := context.Background()
	database := storetest.Open(t)
	answered := &answeredRows{}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = answered })
	service := blockIndexServiceOn(t, traced)

	var markdown strings.Builder
	for _, decision := range []string{"d1", "d2"} {
		fmt.Fprintf(&markdown, ":::decision{#%s}\nWe chose %s.\n:::\n\n", decision, decision)
	}
	for paragraph := range paragraphs {
		fmt.Fprintf(&markdown, "Paragraph %d.\n\n", paragraph)
	}
	document := writeDocumentThroughTheRequestPath(t, service, database, "large", markdown.String())
	if rows := countRows(t, database, "document_blocks", document); rows < paragraphs {
		t.Fatalf("the index of version 1 holds %d blocks, want at least %d", rows, paragraphs)
	}
	service.blockIndexBound = 1
	if err := oweDocumentIndex(ctx, database.Pool, document, service.markingRule); err != nil {
		t.Fatalf("owe the document its index: %v", err)
	}

	for edit, removed := range []string{"d2", "d1"} {
		if _, err := commitAgentEdit(service, document, model.EditOp{Op: "delete", Block: removed}, storedByAgent); err != nil {
			t.Fatalf("remove the decision %s: %v", removed, err)
		}
		var state string
		if err := database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`,
			refs.BlockNodeKind, graphstore.ArtifactRefKey("CORE-1", "CORE", "", "large")+"#"+removed).Scan(&state); err != nil {
			t.Fatalf("read the node of the decision %s: %v", removed, err)
		}
		if state != graphstore.StateGone {
			t.Errorf("the node of the removed decision %s is %s, want it %s", removed, state, graphstore.StateGone)
		}
		if rows, scans := readsOfADeferredIndex(t, service, answered, document, edit+2); rows > most || scans > most {
			t.Errorf("after %s went, the deferred index took %d rows from the server and %d scans of graph_nodes, want at most %d of each for a document of %d blocks",
				removed, rows, scans, most, paragraphs)
		}
	}
}

func readsOfADeferredIndex(t *testing.T, service *Service, answered *answeredRows, document string, version int) (rows, scans int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(lockHoldsIssue)); err != nil {
		t.Fatal(err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := service.JoinWrite(joined, document); err != nil {
		t.Fatalf("join the document: %v", err)
	}
	rendered, _, err := service.captureLiveTextAndAuthors(joined, document, nil)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	nodeScans := func() int64 {
		t.Helper()
		var count int64
		if err := tx.QueryRow(ctx, `
			select coalesce(seq_scan, 0) + coalesce(idx_scan, 0) from pg_stat_xact_user_tables where relid = 'graph_nodes'::regclass
		`).Scan(&count); err != nil {
			t.Fatalf("read the scans of graph_nodes: %v", err)
		}
		return count
	}
	scansBefore, rowsBefore := nodeScans(), answered.count.Load()
	if _, err := service.indexDocument(joined, tx, document, version, time.Now(), rendered.markdown, rendered, nil, indexUnlessLarge); err != nil {
		t.Fatalf("index version %d: %v", version, err)
	}
	rows = answered.count.Load() - rowsBefore
	return rows, nodeScans() - scansBefore
}
