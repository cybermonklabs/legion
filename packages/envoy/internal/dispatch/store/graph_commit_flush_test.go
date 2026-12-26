package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestTheCommitFlushSelectsTheCurrentDeferrableGroups traces the real driver through the commit
// path's flush (graphFlushStatement): which deferrable constraint groups it reads from the catalog
// and sets IMMEDIATE, which each group's log row shows by the empty seal setting its trigger read
// before the seal, and nothing else, and that the commit path sends no other SET CONSTRAINTS.
// Each case runs on a database of its own, with feature groups in schemas of its own.
func TestTheCommitFlushSelectsTheCurrentDeferrableGroups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// A migrated database holds deferrable groups of its own (the comment watermarks'), so the
	// flush sets some; none of them watches the table this transaction writes, and nothing fires.
	t.Run("a write no group watches", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		flushExec(t, db, "create schema flush_unwatched", "create table flush_unwatched.plain_rows (id bigint)")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-unwatched", insertInto("flush_unwatched", "plain_rows"))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireIdentities(t, db, "flush-unwatched", 1)
	})

	// In a database whose catalog holds no deferrable group, the catalog read finds none, and the
	// flush sends no SET CONSTRAINTS: an EXECUTE of the empty list would run a null query string.
	t.Run("no group in the catalog", func(t *testing.T) {
		db := openEmptyTestStore(t)
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		var groups int
		if err := tx.QueryRow(ctx, "select count(*) from pg_catalog.pg_trigger where tgdeferrable").Scan(&groups); err != nil || groups != 0 {
			t.Fatalf("the empty database holds %d deferrable triggers, %v; want none", groups, err)
		}
		if _, err := tx.Exec(ctx, graphFlushStatement); err != nil {
			t.Fatalf("the flush where the catalog holds no group = %v; want it to set nothing", err)
		}
	})

	t.Run("multiple live groups", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_multi_b", "rows_b", "a_group", "")
		createFeatureGroup(t, db, "flush_multi_a", "rows_a", "z_group", "")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-multi", insertInto("flush_multi_b", "rows_b"), insertInto("flush_multi_a", "rows_a"))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireFiredBeforeTheSeal(t, db, "flush_multi_a.z_group", "flush_multi_b.a_group")
		requireIdentities(t, db, "flush-multi", 1)
	})

	t.Run("removed group beside a live group", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_removed", "live_rows", "live_group", "")
		createFeatureGroup(t, db, "flush_removed", "gone_rows", "gone_group", "")
		flushExec(t, db, "drop trigger gone_group on flush_removed.gone_rows")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-removed", insertInto("flush_removed", "live_rows"), insertInto("flush_removed", "gone_rows"))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireFiredBeforeTheSeal(t, db, "flush_removed.live_group")
	})

	t.Run("quoted names and one name in two schemas", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "Flush Mixed", "Mixed Rows", "Group.One", "")
		createFeatureGroup(t, db, "flush_twin_a", "twin_rows", "twin_group", "")
		createFeatureGroup(t, db, "flush_twin_b", "twin_rows", "twin_group", "")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-quoted", insertInto("Flush Mixed", "Mixed Rows"), insertInto("flush_twin_a", "twin_rows"))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		// flush_twin_b's group of the same name, whose table the transaction never wrote, holds
		// nothing pending, so its trigger does not fire. A name the flush quoted wrong would fail the
		// commit.
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireFiredBeforeTheSeal(t, db, "Flush Mixed.Group.One", "flush_twin_a.twin_group")
	})

	t.Run("a relation the transaction does not lock", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_unlocked", "touched_rows", "touched_group", "")
		createFeatureGroup(t, db, "flush_unlocked", "untouched_rows", "untouched_group", "")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-unlocked", insertInto("flush_unlocked", "touched_rows"))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireFiredBeforeTheSeal(t, db, "flush_unlocked.touched_group")
	})

	t.Run("same name as the close in another schema", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_close", "close_rows", "graph_transactions_close", "")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-close", insertInto("flush_close", "close_rows"))
		if err := tx.Commit(ctx); err != nil {
			if errors.Is(err, ErrGraphClosedEarly) {
				t.Fatalf("the flush fired the public graph close before the seal: %v", err)
			}
			t.Fatal(err)
		}
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireFiredBeforeTheSeal(t, db, "flush_close.graph_transactions_close")
		requireIdentities(t, db, "flush-close", 1)
	})

	t.Run("BeforeCommit work", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_before", "step_rows", "step_group", "")
		step := insertInto("flush_before", "step_rows")
		// The step itself opens the graph transaction, so the commit path learns it opened only
		// once the step has run.
		stepCtx := WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return sendGraphBatch(ctx, tx, "flush-before", step)
		})
		from := len(trace.statements())
		tx, err := db.Pool.Begin(stepCtx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := EnableGraphTransaction(tx, ServiceGraphWriter("flush-before")); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(stepCtx); err != nil {
			t.Fatal(err)
		}
		statements := trace.statements()[from:]
		at := requireCommitTail(t, statements, "commit")
		if at == 0 || statements[at-1] != step || !slices.Contains(statements[:at], graphOpenStatement) {
			t.Fatalf("the step's open and write did not come just before the commit tail: %q", statements)
		}
		requireFiredBeforeTheSeal(t, db, "flush_before.step_group")
		requireIdentities(t, db, "flush-before", 1)
	})

	t.Run("prepare", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_prepare_b", "rows_b", "a_group", "")
		createFeatureGroup(t, db, "flush_prepare_a", "rows_a", "z_group", "")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-prepare", insertInto("flush_prepare_b", "rows_b"), insertInto("flush_prepare_a", "rows_a"))
		gid := fmt.Sprintf("graph-flush-test-%d-%d", os.Getpid(), tx.Conn().PgConn().PID())
		err := PrepareTransaction(ctx, tx, gid)
		statements := trace.statements()[from:]
		if err == nil {
			// A prepared transaction outlives its connection and keeps its database from being
			// dropped, so it is resolved whatever this case finds.
			t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), "rollback prepared "+QuoteLiteral(gid)) })
		}
		requireCommitTail(t, statements, "prepare transaction "+QuoteLiteral(gid))
		if err != nil {
			// A server with prepared transactions disabled still runs the real flush, seal and
			// PREPARE in order. It refuses PREPARE itself, so no row of the flushed work is left
			// to read.
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
				t.Fatalf("prepare = %v; want success or PostgreSQL's disabled-prepare refusal", err)
			}
			return
		}
		// COMMIT PREPARED, not ROLLBACK PREPARED, so the log rows the flushed triggers wrote
		// before PREPARE can be read.
		flushExec(t, db, "commit prepared "+QuoteLiteral(gid))
		requireFiredBeforeTheSeal(t, db, "flush_prepare_a.z_group", "flush_prepare_b.a_group")
		requireIdentities(t, db, "flush-prepare", 1)
	})

	t.Run("cascade", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_cascade", "b_rows", "b_group", "")
		createFeatureGroup(t, db, "flush_cascade", "a_rows", "a_group", "insert into flush_cascade.b_rows values (1);")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-cascade", insertInto("flush_cascade", "a_rows"))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireFiredBeforeTheSeal(t, db, "flush_cascade.a_group", "flush_cascade.b_group")
	})

	t.Run("failure publishes nothing", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_failure", "fail_rows", "fail_group", "raise exception 'flush test refusal';")
		flushExec(t, db, "create table flush_failure.kept_rows (id bigint)")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-failure", insertInto("flush_failure", "kept_rows"), insertInto("flush_failure", "fail_rows"))
		err := tx.Commit(ctx)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Message != "flush test refusal" || errors.Is(err, ErrGraphClosedEarly) {
			t.Fatalf("commit = %v; want the flushed trigger's own refusal", err)
		}
		// The seal was queued in the flush's batch; PostgreSQL ran nothing after the failed flush,
		// and the transaction rolled back: no row, no log entry and no identity is left.
		statements := trace.statements()[from:]
		if !slices.Contains(statements, graphFlushStatement) || slices.Contains(statements, "commit") {
			t.Fatalf("a failed flush must stop the commit path before COMMIT: %q", statements)
		}
		for _, table := range []string{"flush_failure.kept_rows", "flush_failure.fail_rows", "flush_log.fired"} {
			if rows := countRows(t, db, "select count(*) from "+table); rows != 0 {
				t.Errorf("%s holds %d rows after the failed flush; want none", table, rows)
			}
		}
		requireIdentities(t, db, "flush-failure", 0)
	})

	t.Run("not opened", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "flush_unopened", "plain_rows", "plain_group", "")
		from := len(trace.statements())
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, insertInto("flush_unopened", "plain_rows")); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		statements := trace.statements()[from:]
		for _, statement := range statements {
			if statement == graphHeadsStatement || statement == graphFlushStatement || isFlush(statement) || isGraphSeal(statement) {
				t.Fatalf("a transaction that never opened sent a head update, a flush or a seal: %q", statements)
			}
		}
		// Its trigger fired at COMMIT, as a deferred trigger does: no flush fired it earlier, and
		// no seal was set.
		requireFiredBeforeTheSeal(t, db, "flush_unopened.plain_group")
	})
}

// TestACommitFlushesTheDeferredTailBeforeItsSeal holds a commit inside its flush: T1's deferred
// trigger needs a row lock a blocker holds, so T1's commit path waits in the flush that fires it,
// after the head update and before the seal. A disjoint graph transaction commits while T1 waits,
// and once the blocker commits T1's flush ends, then its seal, then its COMMIT. The close is
// inert, so no position is drawn. Every step waits on what the database shows.
func TestACommitFlushesTheDeferredTailBeforeItsSeal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trace := new(graphCommitTrace)
	db := flushStore(t, trace)
	// The fixtures, the blocker, the disjoint transaction and every read run on a second pool of
	// the same database, so the trace holds T1's statements alone.
	other := storeWithPool(t, db.Pool.Config().ConnString(), func(*pgxpool.Config) {})
	flushExec(t, other, "create schema flush_tail", "create table flush_tail.gate (id bigint primary key)", "insert into flush_tail.gate values (1)")
	createFeatureGroup(t, other, "flush_tail", "tail_rows", "tail_group", "perform 1 from flush_tail.gate where id = 1 for update;")
	createFeatureGroup(t, other, "flush_tail", "disjoint_rows", "disjoint_group", "")

	blocker, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	if _, err := blocker.Exec(ctx, "select 1 from flush_tail.gate where id = 1 for update"); err != nil {
		t.Fatal(err)
	}
	blockerPID := blocker.Conn().PgConn().PID()

	from := len(trace.statements())
	t1 := openFlushTransaction(t, ctx, db, "flush-tail", insertInto("flush_tail", "tail_rows"))
	t1PID := t1.Conn().PgConn().PID()
	committed := make(chan error, 1)
	go func() { committed <- t1.Commit(ctx) }()

	// waitsOnTheBlocker reads whether T1's backend is queued behind the blocker's transaction.
	waitsOnTheBlocker := func() (bool, error) {
		var waiting bool
		err := other.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_stat_activity
			where pid = $1 and `+lockwaittest.WaitingOn("transactionid")+` and $2::integer = any(pg_catalog.pg_blocking_pids(pid)))`,
			t1PID, blockerPID).Scan(&waiting)
		return waiting, err
	}
	var early error
	returned := false
	testwait.Until(t, "T1's backend to queue behind the blocker's row lock inside its flush, or T1's commit to return", func() (string, bool) {
		select {
		case early = <-committed:
			returned = true
			return "T1's commit returned", true
		default:
		}
		waiting, err := waitsOnTheBlocker()
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("waiting=%t", waiting), waiting
	})
	if returned {
		t.Fatalf("T1's commit returned %v before it waited on the blocker's row lock", early)
	}
	// The database shows where T1 waits: its backend runs the flush, so the seal queued after it has
	// not run. pg_stat_activity may cut the text at track_activity_query_size, which leaves a prefix.
	var running string
	if err := other.Pool.QueryRow(ctx, "select query from pg_catalog.pg_stat_activity where pid = $1", t1PID).Scan(&running); err != nil ||
		!strings.HasPrefix(running, "do $graph_flush$") || !strings.HasPrefix(graphFlushStatement, running) {
		t.Fatalf("while T1 waits, its backend runs %q, %v; want its flush", running, err)
	}

	t2 := openFlushTransaction(t, ctx, other, "flush-tail-disjoint", insertInto("flush_tail", "disjoint_rows"))
	var disjoint error
	testwait.Returns(t, "the disjoint graph transaction to commit while T1 waits in its flush", func() { disjoint = t2.Commit(ctx) })
	if disjoint != nil {
		t.Fatalf("the disjoint graph transaction's commit = %v; want nil", disjoint)
	}
	if waiting, err := waitsOnTheBlocker(); err != nil || !waiting {
		t.Fatalf("T1 waits on the blocker after the disjoint commit: %t, %v; want it still waiting", waiting, err)
	}

	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "T1's commit to return once the blocker committed", committed); err != nil {
		t.Fatalf("T1's commit = %v; want nil", err)
	}
	requireCommitTail(t, trace.statements()[from:], "commit")
	requireFiredBeforeTheSeal(t, other, "flush_tail.disjoint_group", "flush_tail.tail_group")
	if rows := countRows(t, other, "select count(*) from flush_tail.tail_rows"); rows != 1 {
		t.Fatalf("flush_tail.tail_rows holds %d rows; want T1's one", rows)
	}
	requireIdentities(t, other, "flush-tail", 1)
	requireIdentities(t, other, "flush-tail-disjoint", 1)
}

// TestBeginOnOpensASealingGraphTransactionOnAPinnedConnection begins each transaction on a
// connection of its own outside the pool, as an operator pass holds one. The commit arms trace
// that connection's own statements. The raw arms leave a transaction its owner began open or
// aborted on the connection: BeginOn refuses it, and only the owner goes on with it and ends it.
func TestBeginOnOpensASealingGraphTransactionOnAPinnedConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("commit", func(t *testing.T) {
		db := flushStore(t, nil)
		trace := new(graphCommitTrace)
		conn := pinnedConn(t, db, trace)
		tx, err := BeginOn(ctx, conn, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := EnableGraphTransaction(tx, ServiceGraphWriter("pinned-commit")); err != nil {
			t.Fatal(err)
		}
		if err := sendGraphBatch(ctx, tx, "pinned-commit"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		statements := trace.statements()
		at := requireCommitTail(t, statements, "commit")
		if !slices.Contains(statements[:at], graphOpenStatement) {
			t.Fatalf("the pinned transaction's trace holds no open before its commit path: %q", statements)
		}
		requireIdentities(t, db, "pinned-commit", 1)
	})

	t.Run("raw begin", func(t *testing.T) {
		db := flushStore(t, nil)
		conn := connectForTest(t, ctx, db)
		raw, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = raw.Rollback(context.Background()) })
		if err := EnableGraphTransaction(raw, ServiceGraphWriter("pinned-raw")); !errors.Is(err, ErrGraphForeignTransaction) {
			t.Fatalf("enable on the pinned connection's raw transaction = %v; want ErrGraphForeignTransaction", err)
		}
	})

	for _, boundary := range []struct {
		name    string
		atCut   bool
		aborted bool
	}{
		{name: "active raw"},
		{name: "active raw under asof cut", atCut: true},
		{name: "aborted raw", aborted: true},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			db := flushStore(t, nil)
			flushExec(t, db, "create schema flush_pinned_owner", "create table flush_pinned_owner.owner_rows (id bigint primary key, note text)")
			conn := connectForTest(t, ctx, db)
			raw, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Rollback(context.Background()) })
			if _, err := raw.Exec(ctx, "insert into flush_pinned_owner.owner_rows values (1, 'owner row')"); err != nil {
				t.Fatal(err)
			}
			status := byte('T')
			if boundary.aborted {
				// The owner's savepoint preserves its row while the failing statement leaves
				// the connection aborted. Only the owner may recover or end that transaction.
				if _, err := raw.Exec(ctx, "savepoint owner_boundary"); err != nil {
					t.Fatal(err)
				}
				_, err := raw.Exec(ctx, "select 1 / 0")
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
					t.Fatalf("abort the owner's transaction = %v; want division by zero", err)
				}
				status = 'E'
			}
			if got := conn.PgConn().TxStatus(); got != status {
				t.Fatalf("the owner's transaction status = %q; want %q", got, status)
			}
			beginCtx := ctx
			if boundary.atCut {
				beginCtx = asof.WithCut(ctx, asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)))
			}
			tx, err := BeginOn(beginCtx, conn, pgx.TxOptions{})
			if tx != nil || !errors.Is(err, ErrGraphForeignTransaction) {
				t.Fatalf("BeginOn on the owner's transaction = %T, %v; want nil and ErrGraphForeignTransaction", tx, err)
			}
			if got := conn.PgConn().TxStatus(); got != status {
				t.Fatalf("BeginOn changed the owner's transaction status to %q; want %q", got, status)
			}
			if rows := countRows(t, db, "select count(*) from flush_pinned_owner.owner_rows"); rows != 0 {
				t.Fatalf("the observer sees %d owner rows before the owner ended its transaction; want none", rows)
			}
			if boundary.aborted {
				var own int64
				err := raw.QueryRow(ctx, "select count(*) from flush_pinned_owner.owner_rows").Scan(&own)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "25P02" {
					t.Fatalf("the owner's transaction after refusal = %v; want it still aborted", err)
				}
				if _, err := raw.Exec(ctx, "rollback to savepoint owner_boundary"); err != nil {
					t.Fatalf("the owner could not recover its own savepoint: %v", err)
				}
			}
			var own int64
			if err := raw.QueryRow(ctx, "select count(*) from flush_pinned_owner.owner_rows where id = 1 and note = 'owner row'").Scan(&own); err != nil || own != 1 {
				t.Fatalf("the owner reads %d of its uncommitted rows after refusal, %v; want its one row", own, err)
			}
			var note string
			if err := raw.QueryRow(ctx, "update flush_pinned_owner.owner_rows set note = 'owner continued' where id = 1 returning note").Scan(&note); err != nil || note != "owner continued" {
				t.Fatalf("the owner continuing its transaction = %q, %v; want its update to succeed", note, err)
			}
			if rows := countRows(t, db, "select count(*) from flush_pinned_owner.owner_rows"); rows != 0 {
				t.Fatalf("the observer sees %d owner rows before the owner's commit or rollback; want none", rows)
			}
			want := int64(1)
			if boundary.aborted {
				if err := raw.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				want = 0
			} else if err := raw.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if got := conn.PgConn().TxStatus(); got != 'I' {
				t.Fatalf("the connection's status after its owner ended the transaction = %q; want idle", got)
			}
			if rows := countRows(t, db, "select count(*) from flush_pinned_owner.owner_rows where id = 1 and note = 'owner continued'"); rows != want {
				t.Fatalf("the observer sees %d owner rows after the owner ended its transaction; want %d", rows, want)
			}
		})
	}

	t.Run("BeforeCommit", func(t *testing.T) {
		db := flushStore(t, nil)
		createFeatureGroup(t, db, "flush_pinned", "step_rows", "step_group", "")
		trace := new(graphCommitTrace)
		conn := pinnedConn(t, db, trace)
		step := insertInto("flush_pinned", "step_rows")
		stepCtx := WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, step)
			return err
		})
		tx, err := BeginOn(stepCtx, conn, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := EnableGraphTransaction(tx, ServiceGraphWriter("pinned-step")); err != nil {
			t.Fatal(err)
		}
		if err := sendGraphBatch(ctx, tx, "pinned-step"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(stepCtx); err != nil {
			t.Fatal(err)
		}
		statements := trace.statements()
		at := requireCommitTail(t, statements, "commit")
		if at == 0 || statements[at-1] != step {
			t.Fatalf("the BeforeCommit step did not run just before the pinned transaction's commit tail: %q", statements)
		}
		requireFiredBeforeTheSeal(t, db, "flush_pinned.step_group")
		requireIdentities(t, db, "pinned-step", 1)
	})

	t.Run("cut", func(t *testing.T) {
		db := flushStore(t, nil)
		conn := connectForTest(t, ctx, db)
		atCut := asof.WithCut(ctx, asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)))
		tx, err := BeginOn(atCut, conn, pgx.TxOptions{AccessMode: pgx.ReadWrite})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, bound := tx.(*cutTx); !bound {
			t.Fatalf("BeginOn under a cut returned %T; want the cut's transaction", tx)
		}
		var readOnly string
		if err := tx.QueryRow(ctx, "select pg_catalog.current_setting('transaction_read_only')").Scan(&readOnly); err != nil || readOnly != "on" {
			t.Fatalf("transaction_read_only under a cut = %q, %v; want on", readOnly, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		refusedMethod := func(err error) string {
			var refused *RefusedAtCutError
			if !errors.As(err, &refused) {
				return ""
			}
			return refused.Method
		}
		_, err = BeginOn(atCut, conn, pgx.TxOptions{BeginQuery: "begin"})
		_, poolErr := db.Pool.BeginTx(atCut, pgx.TxOptions{BeginQuery: "begin"})
		if refusedMethod(err) == "" || refusedMethod(err) != refusedMethod(poolErr) {
			t.Fatalf("BeginOn with a begin query under a cut = %v, Pool.BeginTx = %v; want the same refusal", err, poolErr)
		}
		if status := conn.PgConn().TxStatus(); status != 'I' {
			t.Fatalf("the refused begin left the pinned connection in transaction status %q; want idle", status)
		}
	})

	t.Run("advisory lock", func(t *testing.T) {
		db := flushStore(t, nil)
		conn := connectForTest(t, ctx, db)
		const key = 80721098
		if _, err := conn.Exec(ctx, "select pg_catalog.pg_advisory_lock($1)", int64(key)); err != nil {
			t.Fatal(err)
		}
		tx, err := BeginOn(ctx, conn, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		var backend uint32
		if err := tx.QueryRow(ctx, "select pg_catalog.pg_backend_pid()").Scan(&backend); err != nil || backend != conn.PgConn().PID() {
			t.Fatalf("the transaction ran on backend %d, %v; want the pinned connection's %d", backend, err, conn.PgConn().PID())
		}
		if err := EnableGraphTransaction(tx, ServiceGraphWriter("pinned-lock")); err != nil {
			t.Fatal(err)
		}
		if err := sendGraphBatch(ctx, tx, "pinned-lock"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		held := countRows(t, db, fmt.Sprintf(`select count(*) from pg_catalog.pg_locks where locktype = 'advisory' and granted
			and pid = %d and classid = 0 and objid = %d and objsubid = 1
			and database = (select d.oid from pg_catalog.pg_database d where d.datname = pg_catalog.current_database())`, conn.PgConn().PID(), key))
		if held != 1 {
			t.Fatalf("the pinned connection holds %d of its session advisory locks after the commit; want 1", held)
		}
		requireIdentities(t, db, "pinned-lock", 1)
	})
}

// flushStore is a store of its own for one flush case, its pool traced by trace where trace is
// not nil, with the log every feature group of the case writes when its trigger fires
// (flush_log.fired, createFeatureGroup).
func flushStore(t *testing.T, trace *graphCommitTrace) *Store {
	t.Helper()
	db := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		if trace != nil {
			config.ConnConfig.Tracer = trace
		}
	})
	flushExec(t, db, "create schema flush_log", "create table flush_log.fired (seq bigint generated always as identity, grp text not null, sealed text)")
	return db
}

// flushExec runs each statement on db's pool, outside any transaction of the case's own.
func flushExec(t *testing.T, db *Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// createFeatureGroup creates a feature group: schema, where it is absent, its table, and on that
// table a deferrable, initially deferred constraint trigger named group, whose function runs
// before and then logs schema.group with the seal setting it reads (dispatch.graph_sealed), which
// is empty before the seal and the identity after it.
func createFeatureGroup(t *testing.T, db *Store, schema, table, group, before string) {
	t.Helper()
	rows := pgx.Identifier{schema, table}.Sanitize()
	function := pgx.Identifier{schema, "fire " + group}.Sanitize()
	flushExec(t, db,
		"create schema if not exists "+pgx.Identifier{schema}.Sanitize(),
		"create table if not exists "+rows+" (id bigint)",
		"create function "+function+"() returns trigger language plpgsql as $$ begin "+before+
			" insert into flush_log.fired (grp, sealed) values ("+QuoteLiteral(schema+"."+group)+
			", pg_catalog.current_setting('dispatch.graph_sealed', true)); return null; end $$",
		"create constraint trigger "+pgx.Identifier{group}.Sanitize()+" after insert on "+rows+
			" deferrable initially deferred for each row execute function "+function+"()",
	)
}

// insertInto is the write of one row into schema.table.
func insertInto(schema, table string) string {
	return "insert into " + pgx.Identifier{schema, table}.Sanitize() + " values (1)"
}

// isFlush reports whether statement is a SET CONSTRAINTS statement, in whatever case.
func isFlush(statement string) bool {
	return strings.HasPrefix(strings.ToLower(statement), "set constraints")
}

// openFlushTransaction begins a pool transaction on db under ctx, enables it for service, and
// opens it with one batch that registers the person node service names and queues writes.
func openFlushTransaction(t *testing.T, ctx context.Context, db *Store, service string, writes ...string) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := EnableGraphTransaction(tx, ServiceGraphWriter(service)); err != nil {
		t.Fatal(err)
	}
	if err := sendGraphBatch(ctx, tx, service, writes...); err != nil {
		t.Fatal(err)
	}
	return tx
}

// sendGraphBatch sends one write batch on tx that registers the person node named node and queues
// writes, or a select where there are none: the open of an enabled transaction's first graph batch.
func sendGraphBatch(ctx context.Context, tx pgx.Tx, node string, writes ...string) error {
	batch := graphBatch(ctx, node, writes...)
	return batch.Send(ctx, tx)
}

// sendLastGraphBatch is sendGraphBatch for the transaction's last write batch (SendLast).
func sendLastGraphBatch(ctx context.Context, tx pgx.Tx, node string, writes ...string) error {
	batch := graphBatch(ctx, node, writes...)
	return batch.SendLast(ctx, tx)
}

// graphBatch is the write batch sendGraphBatch sends.
func graphBatch(ctx context.Context, node string, writes ...string) WriteBatch {
	batch := NewWriteBatch(ctx)
	batch.RegisterGraphNode("person", node)
	if len(writes) == 0 {
		writes = []string{"select 1"}
	}
	for _, write := range writes {
		batch.Queue("", write)
	}
	return batch
}

// tupleFromPerson appends a value tuple from the person node named, so the transaction changes
// that node and its head moves (graphHeadsStatement).
func tupleFromPerson(node string) string {
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('person', ` + QuoteLiteral(node) + `, 'last_batch_test', 'value', 'changed', now(), '{}'::jsonb, 0, true)`
}

// TestTheLastWriteBatchCarriesTheCommitTail traces the real driver through a writer's last write
// batch (WriteBatch.SendLast): the batch carries the commit tail after its own statements - the
// head update, the flush, the seal - and the commit sends COMMIT alone, so the write phase holds
// its transaction id for that batch and the COMMIT (INFRA-636's window). Deferred work fires before
// the seal, the node the batch changed has its head moved to the transaction, and a node it only
// held keeps its revision. A transaction with a BeforeCommit step gets
// its tail at the commit, after the step; a batch after the last is refused; a transaction that is
// not enabled sends no tail.
func TestTheLastWriteBatchCarriesTheCommitTail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("in the batch", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		createFeatureGroup(t, db, "last_batch", "rows", "last_group", "")
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := EnableGraphTransaction(tx, ServiceGraphWriter("last-batch")); err != nil {
			t.Fatal(err)
		}
		from := len(trace.statements())
		write := insertInto("last_batch", "rows")
		change := tupleFromPerson("last-batch")
		if err := sendLastGraphBatch(ctx, tx, "last-batch", write, change); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		statements := trace.statements()[from:]
		want := []string{graphOpenStatement, write, change, graphHeadsStatement, graphFlushStatement}
		if len(statements) != 7 || !slices.Equal(statements[:5], want) || !isGraphSeal(statements[5]) || statements[6] != "commit" {
			t.Fatalf("the last batch and its commit sent %q; want the open, the writes, the head update, the flush and the seal in the batch, then COMMIT alone: %q", statements, want)
		}
		requireFiredBeforeTheSeal(t, db, "last_batch.last_group")
		requireIdentities(t, db, "last-batch", 1)
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select h.last_transaction_id = t.id and h.last_changed_at is not null
			from graph_node_heads h, graph_transactions t
			where h.kind = 'person' and h.id = 'last-batch' and t.service = 'last-batch'`).Scan(&recorded); err != nil || !recorded {
			t.Fatalf("the node's head names its transaction: %t, %v; want true", recorded, err)
		}
	})

	t.Run("a later open batch", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		tx := openFlushTransaction(t, ctx, db, "last-later")
		from := len(trace.statements())
		if err := sendLastGraphBatch(ctx, tx, "last-later", tupleFromPerson("last-later")); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		statements := trace.statements()[from:]
		want := []string{graphLockStatement, tupleFromPerson("last-later"), graphHeadsStatement, graphFlushStatement}
		if len(statements) != 6 || !slices.Equal(statements[:4], want) || !isGraphSeal(statements[4]) || statements[5] != "commit" {
			t.Fatalf("the later last batch and its commit sent %q; want %q", statements, want)
		}
		var heads int64
		if err := db.Pool.QueryRow(ctx, `select count(*) from graph_node_heads h join graph_transactions t on t.id = h.last_transaction_id
			where t.service = 'last-later' and h.kind = 'person' and h.id = 'last-later'`).Scan(&heads); err != nil || heads != 1 {
			t.Fatalf("heads naming the transaction = %d, %v; want the node it holds", heads, err)
		}
	})

	t.Run("BeforeCommit", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		step := "select 'last before commit'"
		stepCtx := WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, step)
			return err
		})
		tx, err := db.Pool.Begin(stepCtx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := EnableGraphTransaction(tx, ServiceGraphWriter("last-step")); err != nil {
			t.Fatal(err)
		}
		from := len(trace.statements())
		if err := sendLastGraphBatch(stepCtx, tx, "last-step"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(stepCtx); err != nil {
			t.Fatal(err)
		}
		statements := trace.statements()[from:]
		if at := requireCommitTail(t, statements, "commit"); at == 0 || statements[at-1] != step || slices.ContainsFunc(statements[:at], isGraphSeal) {
			t.Fatalf("the step did not run before a commit tail the last batch left to the commit: %q", statements)
		}
		requireIdentities(t, db, "last-step", 1)
	})

	t.Run("a batch after the last", func(t *testing.T) {
		db := flushStore(t, nil)
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if err := EnableGraphTransaction(tx, ServiceGraphWriter("last-after")); err != nil {
			t.Fatal(err)
		}
		if err := sendLastGraphBatch(ctx, tx, "last-after"); err != nil {
			t.Fatal(err)
		}
		if err := sendGraphBatch(ctx, tx, "last-after"); !errors.Is(err, ErrGraphTransactionSealed) {
			t.Fatalf("a batch after the last = %v; want ErrGraphTransactionSealed", err)
		}
	})

	t.Run("not enabled", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		from := len(trace.statements())
		if err := sendLastGraphBatch(ctx, tx, "last-unenabled"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if statements := trace.statements()[from:]; !slices.Equal(statements, []string{"select 1", "commit"}) {
			t.Fatalf("a transaction that is not enabled sent %q; want its batch and COMMIT alone", statements)
		}
	})
}

// requireCommitTail fails t unless statements, one transaction's statements in the order they
// started, end with its commit tail (graphState.commitTail) - the head update of the one node the
// case's batch wrote, the flush, the seal - then end, the COMMIT or the PREPARE, and unless they
// hold no SET CONSTRAINTS of their own: the flush sets the groups inside its one statement. It
// returns the index of the tail's first statement, the head update.
func requireCommitTail(t *testing.T, statements []string, end string) int {
	t.Helper()
	at := len(statements) - 4
	if at < 0 || statements[at] != graphHeadsStatement || statements[at+1] != graphFlushStatement || !isGraphSeal(statements[at+2]) || statements[at+3] != end {
		t.Fatalf("the commit path sent %q; want it to end with the head update, the flush, the seal, then %q", statements, end)
	}
	if slices.ContainsFunc(statements, isFlush) {
		t.Fatalf("the transaction sent a SET CONSTRAINTS statement of its own: %q", statements)
	}
	return at
}

// firedGroup is one row of a case's log: the group whose trigger fired, and the seal setting it
// read then, empty before the seal.
type firedGroup struct {
	Group, Sealed string
}

// requireFiredBeforeTheSeal fails t unless db's log holds groups, each once and in any order, each
// fired before the seal, and nothing else.
func requireFiredBeforeTheSeal(t *testing.T, db *Store, groups ...string) {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), "select grp, coalesce(sealed, '') from flush_log.fired order by grp collate \"C\"")
	if err != nil {
		t.Fatal(err)
	}
	fired, err := pgx.CollectRows(rows, pgx.RowToStructByPos[firedGroup])
	if err != nil {
		t.Fatal(err)
	}
	want := make([]firedGroup, len(groups))
	for index, group := range groups {
		want[index] = firedGroup{Group: group}
	}
	slices.SortFunc(want, func(a, b firedGroup) int { return strings.Compare(a.Group, b.Group) })
	if !slices.Equal(fired, want) {
		t.Fatalf("the feature groups fired %+v; want %q, each before the seal (an empty seal setting)", fired, groups)
	}
}

// requireIdentities fails t unless db holds want graph_transactions rows of service.
func requireIdentities(t *testing.T, db *Store, service string, want int64) {
	t.Helper()
	if got := countRows(t, db, "select count(*) from graph_transactions where service = "+QuoteLiteral(service)); got != want {
		t.Fatalf("graph_transactions holds %d rows of %s; want %d", got, service, want)
	}
}

// countRows is the count query answers on db's pool.
func countRows(t *testing.T, db *Store, query string) int64 {
	t.Helper()
	var count int64
	if err := db.Pool.QueryRow(context.Background(), query).Scan(&count); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return count
}

// pinnedConn is a connection of its own to db's database, outside its pool, as Connect opens
// one, traced by trace, closed when t ends.
func pinnedConn(t *testing.T, db *Store, trace *graphCommitTrace) *pgx.Conn {
	t.Helper()
	config := db.Pool.Config().ConnConfig
	config.Tracer = trace
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
