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

// The ask's count read (QueueAskBacklinkCounts) holds the live count wherever no stored count is
// exact, so it runs under backlinkCountStatementTimeout, not the role's default, and the statement
// a caller queues after it in the batch reads the caller's own bound. The kept-count worker's reads
// run under its own transaction's bounds (keptCountBegin) and never take the live count's: an ask's
// reader keys and its count (keptAskParts) and the expansion of the pending rows (expand) each run
// at keptCountStatementBound, so a unit held past it ends at that bound with an error of its own,
// before keptCountTransactionBound closes its connection. The read's count is read where it runs,
// through the test's rewrite (WithCountStatement) as above; the worker's reads before each query
// and inside any pipeline it sends (workerBoundProbe), so a read lifted to another bound in its own
// pipeline is seen at that bound; and the expansion by a statement-level trigger on backlink_marks,
// the table its insert writes.
func TestTheAsksCountRunsUnderTheBacklinkCountsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	reading := WithCountStatement(ctx, func(statement, _ string, _ []string, _ bool) string {
		return `select (select setting from pg_settings where name = 'statement_timeout'), count(*)::int from (` + statement + `) counted`
	})
	bound := strconv.FormatInt(backlinkCountStatementTimeout.Milliseconds(), 10)

	tx := storetest.BoundedTransaction(t, database, callersStatementTimeout)
	batch := &pgx.Batch{}
	counts := map[string]int{}
	if err := QueueAskBacklinkCounts(reading, batch, model.Actor{}, []string{uuid.NewString()}, counts); err != nil {
		t.Fatalf("queue the ask's count: %v", err)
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
	if _, ok := counts[bound]; !ok || len(counts) != 1 {
		t.Fatalf("the ask's count ran under statement_timeout %v (milliseconds), want the backlink count's bound, %s", counts, bound)
	}
	if later != callersStatementTimeout {
		t.Fatalf("statement_timeout = %s for the statement after the ask's count in the caller's batch, want the caller's own %s back", later, callersStatementTimeout)
	}

	unit, err := (&KeptCounts{Pool: database.Pool}).begin(ctx)
	if err != nil {
		t.Fatalf("open a transaction as the worker does: %v", err)
	}
	defer func() { _ = unit.Rollback(ctx) }()
	probe := &workerBoundProbe{Tx: unit, t: t}
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	if _, _, _, err := keptAskParts(ctx, probe, statement, uuid.NewString()); err != nil {
		t.Fatalf("count an ask as the worker does: %v", err)
	}
	if want := []time.Duration{keptCountStatementBound, keptCountStatementBound}; !slices.Equal(probe.seen, want) {
		t.Fatalf("the worker's reader keys and count ran under statement_timeout %v, want the worker's own bound for each, %v", probe.seen, want)
	}

	seen := storetest.RecordStatementTimeouts(t, database, "backlink_marks", "insert")
	if _, err := database.Pool.Exec(ctx, `insert into backlink_pending (kind, key) values ('graph_node', 'issue:BOUND-1')`); err != nil {
		t.Fatalf("leave a pending row: %v", err)
	}
	if worked, err := (&KeptCounts{Pool: database.Pool}).expand(ctx); err != nil || !worked {
		t.Fatalf("expand the pending row = %t, %v; want it expanded", worked, err)
	}
	if got := seen(database.Pool); !slices.Equal(got, []time.Duration{keptCountStatementBound}) {
		t.Fatalf("the worker's expansion ran under statement_timeout %v, want the worker's own bound, [%s]", got, keptCountStatementBound)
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

func TestARewriteDropsAnOwnersOldWindowsWithAndWithoutTheKeyFunction(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, schema, ids string }{
		{"the function is there", `select`, windowIDsByFunction},
		{"an older schema", `drop function public.dispatch_embedding_window_keys(text, text[])`, windowIDsByTable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(t.Context(), test.schema); err != nil {
				t.Fatal(err)
			}
			ctx, err := OmitMissingWindowKeys(t.Context(), database)
			if err != nil {
				t.Fatal(err)
			}
			if got := ownerWindowIDs(ctx); got != test.ids {
				t.Errorf("the write finds the owner's rows by %q, want %q", got, test.ids)
			}
			rewritten, other := uuid.NewString(), uuid.NewString()
			for _, write := range []struct {
				owner  string
				blocks []string
			}{{rewritten, []string{"b1", "b2"}}, {other, []string{"b1"}}, {rewritten, []string{"b2", "b3"}}} {
				var windows []itemblocks.Window
				for _, block := range write.blocks {
					windows = append(windows, itemblocks.Window{IDSuffix: block, Covers: []string{block}, Text: "The window of " + block})
				}
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					return writeWindows(ctx, tx, DocumentWindowKind, write.owner, windows, blockState{query: `select 'v1'::text as block_state`})
				}); err != nil {
					t.Fatalf("write the windows %v: %v", write.blocks, err)
				}
			}
			for owner, want := range map[string][]string{rewritten: {rewritten + "#b2", rewritten + "#b3"}, other: {other + "#b1"}} {
				var got []string
				if err := database.Pool.QueryRow(ctx, `select array_agg(id order by id) from embeddings where kind = $1 and id like $2 || '#%'`,
					DocumentWindowKind, owner).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("owner %s holds the windows %v, want %v", owner, got, want)
				}
			}
		})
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

type workerBoundProbe struct {
	pgx.Tx
	t    *testing.T
	seen []time.Duration
}

func (p *workerBoundProbe) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.seen = append(p.seen, storetest.StatementTimeoutIn(p.t, p.Tx, "before the worker's read"))
	return p.Tx.Query(ctx, sql, args...)
}

func (p *workerBoundProbe) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	p.seen = append(p.seen, storetest.StatementTimeoutIn(p.t, p.Tx, "before the worker's read"))
	return p.Tx.QueryRow(ctx, sql, args...)
}

func (p *workerBoundProbe) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return p.Tx.SendBatch(ctx, storetest.ProbeRestores(batch, &p.seen))
}
