package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const callersStatementTimeout = 7 * time.Second

// The edges a reference read lists (readEdgeRows, through Edges and ReferencedBy) are read under
// edgesStatementTimeout, not the role's default, and the statements after that read - the node
// loaders, a caller's - run under the bound in force before it. The bound is read in the read's own
// pipeline, just after the statement (boundProbe), on the pool and in a caller's transaction with a
// bound of its own.
func TestTheEdgesReadRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	onPool := &boundProbe{BatchQueryer: database.Pool}
	if _, err := Edges(ctx, onPool, model.ServerReader, Query{Direction: "in", Kind: "issue", ID: "BOUND-1"}); err != nil {
		t.Fatalf("read the edges on the pool: %v", err)
	}
	if !slices.Equal(onPool.seen, []time.Duration{edgesStatementTimeout}) {
		t.Fatalf("the edges statement ran under statement_timeout %v on the pool, want its own bound, [%s]", onPool.seen, edgesStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the read"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the read, want the role's default %s", after, store.RoleStatementTimeout)
	}

	inTransaction := &boundProbe{BatchQueryer: storetest.BoundedTransaction(t, database, callersStatementTimeout)}
	if _, err := ReferencedBy(ctx, inTransaction, model.ServerReader, "BOUND-1/spec", text.Origins{}); err != nil {
		t.Fatalf("read what references a document in a caller's transaction: %v", err)
	}
	if !slices.Equal(inTransaction.seen, []time.Duration{edgesStatementTimeout}) {
		t.Fatalf("the edges statement ran under statement_timeout %v in a caller's transaction, want its own bound, [%s]", inTransaction.seen, edgesStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, inTransaction, "in the caller's transaction after the read"); after != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s in the caller's transaction after the read, want the caller's own %s back", after, callersStatementTimeout)
	}
}

// The window write (writeWindows) runs its one statement under windowsStatementTimeout, not the
// role's default, in the caller's transaction, and gives that transaction back its own bound
// after it. A statement-level trigger on embedding_window_states, which the statement stamps,
// records the statement_timeout in force inside it: the stamp's insert … on conflict do update
// fires the insert's and the update's statement-level triggers, both inside the one statement.
func TestTheWindowWriteRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seen := storetest.RecordStatementTimeouts(t, database, "embedding_window_states", "insert or update")

	tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
	owner := uuid.NewString()
	windows := []itemblocks.Window{{IDSuffix: "b1", Covers: []string{"b1"}, Text: "A bounded window"}}
	if err := writeWindows(ctx, tx, DocumentWindowKind, owner, windows, blockState{query: `select 'v1'::text as block_state`}); err != nil {
		t.Fatalf("write the windows: %v", err)
	}
	got := seen(tx)
	if len(got) == 0 || slices.ContainsFunc(got, func(bound time.Duration) bool { return bound != windowsStatementTimeout }) {
		t.Fatalf("the window write ran under statement_timeout %v, want its own bound, %s", got, windowsStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the write"); after != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s in the caller's transaction after the write, want the caller's own %s back", after, callersStatementTimeout)
	}
}

// A document's block_refs stamp (queueStamp) runs its update under blockRefsStampStatementTimeout,
// not the role's default, in the caller's transaction, and gives that transaction back its own
// bound after it. A statement-level trigger on block_refs records the statement_timeout in force
// inside the update, which fires it whether or not the update names a row.
func TestTheBlockRefsStampRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seen := storetest.RecordStatementTimeouts(t, database, "block_refs", "update")

	tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
	if err := Stamp(ctx, tx, "artifact", uuid.NewString(), 1); err != nil {
		t.Fatalf("stamp the document's block references: %v", err)
	}
	if got := seen(tx); !slices.Equal(got, []time.Duration{blockRefsStampStatementTimeout}) {
		t.Fatalf("the block_refs stamp ran under statement_timeout %v, want its own bound, [%s]", got, blockRefsStampStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the stamp"); after != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s in the caller's transaction after the stamp, want the caller's own %s back", after, callersStatementTimeout)
	}
}

// The reconciliation's record (RecordExcerpts) and the marking's owe of a stale document
// (markStaleDocumentStatement) each write every mention row of one document, so each runs under
// excerptWriteStatementTimeout, not the role's default. The record, in a caller's transaction with
// a bound of its own, gives that transaction its bound back after it. The marking owes two
// documents in one batch, whose second owe shows the bound still in force after the first. A
// statement-level trigger on refs records the statement_timeout in force inside each update.
func TestTheExcerptWritesRunUnderTheirOwnBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	excerpts := map[Target]model.GraphExcerpt{{Kind: "issue", ID: "CORE-1"}: {BlockID: "b1", Text: "see dispatch://CORE-1"}}
	document := owedDocument(t, database, "bounded")
	other := owedDocument(t, database, "bounded-other")
	if _, err := RecordExcerpts(ctx, database.Pool, other, 1, excerpts); err != nil {
		t.Fatalf("record the other document's excerpts: %v", err)
	}
	seen := storetest.RecordStatementTimeouts(t, database, "refs", "update")

	tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
	if _, err := RecordExcerpts(ctx, tx, document, 1, excerpts); err != nil {
		t.Fatalf("record the document's excerpts: %v", err)
	}
	if got := seen(tx); !slices.Equal(got, []time.Duration{excerptWriteStatementTimeout}) {
		t.Fatalf("the record ran under statement_timeout %v, want its own bound, [%s]", got, excerptWriteStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the record"); after != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s in the caller's transaction after the record, want the caller's own %s back", after, callersStatementTimeout)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the record: %v", err)
	}

	for _, stale := range []string{document, other} {
		if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'v2', '[]')`, stale); err != nil {
			t.Fatalf("write version 2 of %s with no record: %v", stale, err)
		}
	}
	if marked, err := MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 2 {
		t.Fatalf("marked stale = %d, %v; want each document's one mention", marked, err)
	}
	want := []time.Duration{excerptWriteStatementTimeout, excerptWriteStatementTimeout, excerptWriteStatementTimeout}
	if got := seen(database.Pool); !slices.Equal(got, want) {
		t.Fatalf("the record and the marking's two owes ran under statement_timeout %v, want their own bound for each, %v", got, want)
	}
}

type boundProbe struct {
	BatchQueryer
	seen []time.Duration
}

func (p *boundProbe) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return p.BatchQueryer.SendBatch(ctx, storetest.ProbeRestores(batch, &p.seen))
}
