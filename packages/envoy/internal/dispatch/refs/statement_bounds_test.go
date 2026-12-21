package refs

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// callersStatementTimeout is the bound a caller's transaction sets of its own in the tests below,
// unlike both the role's default and any read's own bound, so a statement that runs under it after
// a bounded read shows that read gave the transaction back the bound it had.
const callersStatementTimeout = 7 * time.Second

// The backlink count runs its statement under backlinkCountStatementTimeout, not the role's
// default, whichever half sends it, and gives the statements after it the bound in force before.
// The statement is read where it runs: the test's rewrite (WithCountStatement) wraps the count in a
// statement that answers the statement_timeout in force inside it as its one address. The
// sequential half runs on the pool, after which the pool's own is the role's default, and in a
// caller's transaction with a bound of its own, which the transaction has again after it; the
// batched half runs in a caller's batch, whose statement queued after the count reads the
// caller's bound.
func TestTheBacklinkCountRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	reading := WithCountStatement(ctx, func(statement, _ string, _ []string, _ bool) string {
		return `select (select setting from pg_settings where name = 'statement_timeout'), count(*)::int from (` + statement + `) counted`
	})
	bound := strconv.FormatInt(backlinkCountStatementTimeout.Milliseconds(), 10)
	requireCountRanUnder := func(counts map[string]int, where string) {
		t.Helper()
		if _, ok := counts[bound]; !ok || len(counts) != 1 {
			t.Fatalf("the count %s ran under statement_timeout %v (milliseconds), want its own bound, %s", where, counts, bound)
		}
	}

	counts, err := BacklinkCounts(reading, database.Pool, model.Actor{}, "issue", []string{"BOUND-1"}, nil)
	if err != nil {
		t.Fatalf("count on the pool: %v", err)
	}
	requireCountRanUnder(counts, "on the pool")
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the count"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the count, want the role's default %s", after, store.RoleStatementTimeout)
	}

	tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
	if counts, err = BacklinkCounts(reading, tx, model.Actor{}, "issue", []string{"BOUND-1"}, nil); err != nil {
		t.Fatalf("count in a caller's transaction: %v", err)
	}
	requireCountRanUnder(counts, "in a caller's transaction")
	if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the count"); after != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s in the caller's transaction after the count, want the caller's own %s back", after, callersStatementTimeout)
	}

	batch := &pgx.Batch{}
	counts = map[string]int{}
	if err := QueueBacklinkCounts(reading, batch, model.Actor{}, "ask", []string{uuid.NewString(), uuid.NewString()}, AskBacklinkExclusions, counts); err != nil {
		t.Fatalf("queue the count: %v", err)
	}
	var later time.Duration
	batch.Queue(`select setting::bigint from pg_settings where name = 'statement_timeout'`).QueryRow(func(row pgx.Row) error {
		var milliseconds int64
		err := row.Scan(&milliseconds)
		later = time.Duration(milliseconds) * time.Millisecond
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("send the caller's batch: %v", err)
	}
	requireCountRanUnder(counts, "in a caller's batch")
	if later != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s for the statement after the count in the caller's batch, want the caller's own %s back", later, callersStatementTimeout)
	}
}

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
	if _, err := Edges(ctx, onPool, model.Actor{}, Query{Direction: "in", Kind: "issue", ID: "BOUND-1"}); err != nil {
		t.Fatalf("read the edges on the pool: %v", err)
	}
	if !slices.Equal(onPool.seen, []time.Duration{edgesStatementTimeout}) {
		t.Fatalf("the edges statement ran under statement_timeout %v on the pool, want its own bound, [%s]", onPool.seen, edgesStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the read"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the read, want the role's default %s", after, store.RoleStatementTimeout)
	}

	inTransaction := &boundProbe{BatchQueryer: storetest.BoundedTransaction(t, database, callersStatementTimeout)}
	if _, err := ReferencedBy(ctx, inTransaction, model.Actor{}, "BOUND-1/spec", text.Origins{}); err != nil {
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

// The block index's insert of the block rows (BlockIndexing.Queue) runs under
// blocksInsertStatementTimeout, not the role's default, in the caller's transaction, and gives
// that transaction back its own bound after it. A statement-level trigger on document_blocks
// records the statement_timeout in force inside each statement that inserts there, which is that
// insert alone: the write of respelled blocks updates and the drop of removed blocks deletes.
func TestTheBlockRowsInsertRunsUnderItsOwnBoundAndGivesTheEarlierOneBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seen := storetest.RecordStatementTimeouts(t, database, "document_blocks", "insert")

	tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
	createReferenceProject(t, tx, "BNDS")
	createReferenceIssue(t, tx, "BNDS-1", "BNDS")
	artifact, _ := createReferenceArtifact(t, tx, "BNDS-1", "BNDS", "spec-md")
	markdown, blocks := documentOf([]part{{"b1", "paragraph", "One."}, {"b2", "paragraph", "Two."}})
	at := writeStoredVersion(t, tx, artifact, 1, markdown)
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 1, at, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 1: %v", err)
	}
	if got := seen(tx); !slices.Equal(got, []time.Duration{blocksInsertStatementTimeout}) {
		t.Fatalf("the block rows' insert ran under statement_timeout %v, want its own bound, [%s]", got, blocksInsertStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, tx, "in the caller's transaction after the index"); after != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s in the caller's transaction after the index, want the caller's own %s back", after, callersStatementTimeout)
	}
}

// boundProbe is a BatchQueryer that sends each pipeline with a read of the statement_timeout in
// force queued just before each statement that gives a bounded statement's transaction its earlier
// bound back (storetest.ProbeRestores), whose reads it keeps in seen.
type boundProbe struct {
	BatchQueryer
	seen []time.Duration
}

func (p *boundProbe) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return p.BatchQueryer.SendBatch(ctx, storetest.ProbeRestores(batch, &p.seen))
}
