package storetest

import (
	"context"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A Record runs in a parallel test, which a Measure refuses
// (TestAMeasureInAParallelTestStopsBeforeItMeasures), because it claims nothing of the process:
// while its operation runs, GOMAXPROCS, the GC percent and the memory limit are what they were
// before it, where a Measure adds idle Ps and holds the collector off (runWithIdlePs,
// runWithoutCollector); the marked transaction's BEGIN locks no thread
// (XidTracer.lockTransaction); and no statement is read off a thread's clocks. It answers the
// marked transaction that committed, with its statements as they ran - BEGIN, the write, COMMIT,
// in that order - and the write's own result says it wrote. A marked transaction that rolled back
// is not among what it answers, nor is a transaction of the same pool on an unmarked context. A
// second Record on the tracer while the first records stops before it records, and leaves the
// first's capture whole. This test runs in both builds: a Record does the same in each.
func TestARecordInAParallelTestHoldsTheMarkedTransactionsStatements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	if _, err := database.Pool.Exec(ctx, `create table xid_recorded (id int primary key)`); err != nil {
		t.Fatalf("create the table the transactions write: %v", err)
	}
	tracer := NewXidTracer()
	traced := &store.Store{Pool: Traced(t, database.Pool, tracer, nil)}
	transaction := func(ctx context.Context, write string, end func(pgx.Tx, context.Context) error, inside func()) {
		tx, err := traced.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, write); err != nil {
			t.Fatalf("write %q: %v", write, err)
		}
		inside()
		if err := end(tx, ctx); err != nil {
			t.Fatalf("end the transaction: %v", err)
		}
	}
	type settings struct {
		procs   int
		percent uint64
		limit   int64
	}
	read := func() settings {
		percent := []metrics.Sample{{Name: "/gc/gogc:percent"}}
		metrics.Read(percent)
		return settings{procs: runtime.GOMAXPROCS(0), percent: percent[0].Value.Uint64(), limit: debug.SetMemoryLimit(-1)}
	}
	const write = "insert into xid_recorded (id) values (1)"

	before := read()
	var during settings
	transactions := tracer.Record(t, func() {
		during = read()
		transaction(MarkXid(ctx), write, pgx.Tx.Commit, func() {
			tracer.mu.Lock()
			held := len(tracer.locked)
			tracer.mu.Unlock()
			if held != 0 {
				t.Errorf("the marked transaction's BEGIN locked %d thread(s) (XidTracer.lockTransaction), want a Record to lock none", held)
			}
		})
		transaction(MarkXid(ctx), "insert into xid_recorded (id) values (3)", pgx.Tx.Rollback, func() {})
		transaction(ctx, "insert into xid_recorded (id) values (2)", pgx.Tx.Commit, func() {})

		stopping := &stoppingTB{TB: t}
		nested := make(chan bool)
		go func() {
			ran := false
			defer func() { nested <- ran }()
			tracer.Record(stopping, func() { ran = true })
		}()
		if testwait.Receive(t, "the second Record to stop", nested) {
			t.Error("a second Record on the tracer while the first records ran its operation, want it stopped before it records")
		}
		if stopped := stopping.stop(); !strings.Contains(stopped, "already recording") {
			t.Errorf("a second Record on the tracer while the first records stopped with %q, want a stop that says the tracer is already recording", stopped)
		}
	})
	if during != before {
		t.Errorf("while a Record ran its operation the process ran with GOMAXPROCS %d, GC percent %d and memory limit %d, want them as before it: %d, %d and %d",
			during.procs, during.percent, during.limit, before.procs, before.percent, before.limit)
	}

	var answered strings.Builder
	for _, transaction := range transactions {
		answered.WriteString("\n ")
		for _, statement := range transaction.Statements {
			answered.WriteString(" " + statement.SQL + ";")
		}
	}
	if len(transactions) != 1 {
		t.Fatalf("the Record answered %d transaction(s), want the one committed marked transaction:%s", len(transactions), answered.String())
	}
	if !transactions[0].Committed {
		t.Errorf("the Record answered a transaction that did not commit, want only committed ones:%s", answered.String())
	}
	statements := transactions[0].Statements
	var listing strings.Builder
	for _, statement := range statements {
		listing.WriteString("\n  " + statement.SQL)
	}
	want := []string{"begin", write, "commit"}
	if len(statements) != len(want) {
		t.Fatalf("the marked transaction ran %d statements, want %d (%s):%s", len(statements), len(want), strings.Join(want, ", "), listing.String())
	}
	for i, statement := range statements {
		if !strings.EqualFold(strings.TrimSpace(statement.SQL), want[i]) {
			t.Errorf("statement %d of the marked transaction is %q, want %q:%s", i, statement.SQL, want[i], listing.String())
		}
		if !statement.Marked {
			t.Errorf("statement %d (%s) is not marked, want every statement of the marked transaction marked", i, statement.SQL)
		}
		if wrote := statement.SQL == write; statement.Wrote != wrote {
			t.Errorf("statement %d (%s) wrote: %t, want %t", i, statement.SQL, statement.Wrote, wrote)
		}
		if statement.Start.IsZero() || statement.End.Before(statement.Start) {
			t.Errorf("statement %d (%s) ran from %v to %v, want a start and an end at or after it", i, statement.SQL, statement.Start, statement.End)
		}
		if i > 0 && statement.Start.Before(statements[i-1].End) {
			t.Errorf("statement %d (%s) started before statement %d ended, want them in the order they ran", i, statement.SQL, i-1)
		}
		if statement.locked != 0 || statement.started.thread != 0 || statement.ended.thread != 0 {
			t.Errorf("statement %d (%s) was read off a thread's clocks (locked to %d, started on %d, ended on %d), want a Record to read none",
				i, statement.SQL, statement.locked, statement.started.thread, statement.ended.thread)
		}
	}
}

// A request pool's statement under a viewer is one batch that begins its transaction, sets the
// viewer, runs the statement and commits (store.RequestPipeline), so the tracer answers it as a
// whole committed transaction of its own, one statement that wrote, and never as a BEGIN whose
// transaction stays open to take the next statements its backend runs. A transaction the request
// pool begins explicitly, its BEGIN carrying the viewer's settings, is answered as before: its
// BEGIN, its write and its COMMIT.
func TestARecordAnswersARequestPipelineAsATransactionOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	if _, err := database.Pool.Exec(ctx, `create table xid_piped (id int primary key)`); err != nil {
		t.Fatalf("create the table the transactions write: %v", err)
	}
	tracer := NewXidTracer()
	request := Request(t, &store.Store{Pool: Traced(t, database.Pool, tracer, nil)})
	viewed := MarkXid(store.WithViewer(ctx, model.Viewer{Person: "alice@example.com", Open: true}))
	transactions := tracer.Record(t, func() {
		if _, err := request.Pool.Exec(viewed, `insert into xid_piped (id) values (1)`); err != nil {
			t.Fatalf("write on the request pool under a viewer: %v", err)
		}
		tx, err := request.Pool.Begin(viewed)
		if err != nil {
			t.Fatalf("begin on the request pool under a viewer: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(viewed, `insert into xid_piped (id) values (2)`); err != nil {
			t.Fatalf("write in the request pool's transaction: %v", err)
		}
		if err := tx.Commit(viewed); err != nil {
			t.Fatalf("commit the request pool's transaction: %v", err)
		}
	})
	var answered strings.Builder
	for _, transaction := range transactions {
		answered.WriteString("\n ")
		for _, statement := range transaction.Statements {
			answered.WriteString(" " + statement.SQL + ";")
		}
	}
	if len(transactions) != 2 {
		t.Fatalf("the Record answered %d transaction(s), want the pipeline's and the explicit one's:%s", len(transactions), answered.String())
	}
	piped := transactions[0].Statements
	if len(piped) != 1 || !piped[0].Pipeline || !piped[0].Wrote || !strings.Contains(piped[0].SQL, "values (1)") {
		t.Errorf("the first transaction is %d statement(s), want the one pipeline that wrote row 1:%s", len(piped), answered.String())
	}
	explicit := transactions[1].Statements
	if len(explicit) != 3 || xidVerb(explicit[0].SQL) != "begin" || !strings.Contains(explicit[1].SQL, "values (2)") || xidVerb(explicit[2].SQL) != "commit" {
		t.Errorf("the second transaction is %d statement(s), want its BEGIN, the write of row 2 and its COMMIT:%s", len(explicit), answered.String())
	}
}
