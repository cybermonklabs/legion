//go:build testhooks

package refs

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The backlink count runs its statement under backlinkCountStatementTimeout, not the role's
// default, from BacklinkCounts and from QueueBacklinkCounts, and gives the statements after it the
// bound in force before. The statement is read where it runs: the test's rewrite
// (WithCountStatement) wraps the count in a statement that answers the statement_timeout in force
// inside it as its one address. BacklinkCounts runs on the pool, after which the pool's own is the
// role's default, and in a caller's transaction with a bound of its own, which the transaction has
// again after it; QueueBacklinkCounts runs in a caller's batch, whose statement queued after the
// count reads the caller's bound.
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
// run under its own transaction's bounds (keptCountSettings) and never take the live count's: an ask's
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
