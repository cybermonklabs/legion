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
// path's flush: which deferrable constraint groups it reads from the catalog, how the one
// statement that sets them IMMEDIATE names them, and that each group's trigger fires before the
// seal, which its log row shows by the empty seal setting it read. Each case runs on a database of
// its own, with feature groups in schemas of its own.
func TestTheCommitFlushSelectsTheCurrentDeferrableGroups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("empty list", func(t *testing.T) {
		trace := new(graphCommitTrace)
		db := flushStore(t, trace)
		flushExec(t, db, "create schema flush_empty", "create table flush_empty.plain_rows (id bigint)")
		from := len(trace.statements())
		tx := openFlushTransaction(t, ctx, db, "flush-empty", insertInto("flush_empty", "plain_rows"))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		requireCommitTail(t, trace.statements()[from:], "commit")
		requireIdentities(t, db, "flush-empty", 1)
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
		requireCommitTail(t, trace.statements()[from:], "commit", flushOf([2]string{"flush_multi_a", "z_group"}, [2]string{"flush_multi_b", "a_group"}))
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
		requireCommitTail(t, trace.statements()[from:], "commit", flushOf([2]string{"flush_removed", "live_group"}))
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
		// Written out rather than built, so the quoting is the statement's own: "F" sorts before
		// "f" in byte order, and flush_twin_b's group of the same name, whose table the
		// transaction never wrote, is not named.
		requireCommitTail(t, trace.statements()[from:], "commit", `set constraints "Flush Mixed"."Group.One", "flush_twin_a"."twin_group" immediate`)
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
		requireCommitTail(t, trace.statements()[from:], "commit", flushOf([2]string{"flush_unlocked", "touched_group"}))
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
		requireCommitTail(t, trace.statements()[from:], "commit", flushOf([2]string{"flush_close", "graph_transactions_close"}))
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
		at := requireCommitTail(t, statements, "commit", flushOf([2]string{"flush_before", "step_group"}))
		if at == 0 || statements[at-1] != step || !slices.Contains(statements[:at], graphOpenStatement) {
			t.Fatalf("the step's open and write did not come just before the commit path's flush: %q", statements)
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
		requireCommitTail(t, statements, "prepare transaction "+QuoteLiteral(gid), flushOf([2]string{"flush_prepare_a", "z_group"}, [2]string{"flush_prepare_b", "a_group"}))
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
		requireCommitTail(t, trace.statements()[from:], "commit",
			flushOf([2]string{"flush_cascade", "a_group"}), flushOf([2]string{"flush_cascade", "b_group"}))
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
		statements := trace.statements()[from:]
		if !slices.Contains(statements, flushOf([2]string{"flush_failure", "fail_group"})) || slices.ContainsFunc(statements, isGraphSeal) || slices.Contains(statements, "commit") {
			t.Fatalf("a failed flush must stop the commit path before its seal and COMMIT: %q", statements)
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
			if statement == graphDeferredGroupsStatement || isFlush(statement) || isGraphSeal(statement) {
				t.Fatalf("a transaction that never opened sent a group read, a flush or a seal: %q", statements)
			}
		}
		// Its trigger fired at COMMIT, as a deferred trigger does: no flush fired it earlier, and
		// no seal was set.
		requireFiredBeforeTheSeal(t, db, "flush_unopened.plain_group")
	})
}

// TestACommitFlushesTheDeferredTailBeforeItsSeal holds a commit inside its flush: T1's deferred
// trigger needs a row lock a blocker holds, so T1's commit path waits in the SET CONSTRAINTS that
// fires it, after the group read and before the seal. A disjoint graph transaction commits while
// T1 waits, and once the blocker commits T1's flush ends, then its seal, then its COMMIT. The
// close is inert, so no position is drawn. Every step waits on what the database shows.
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
	tailFlush := flushOf([2]string{"flush_tail", "tail_group"})
	if statements := trace.statements()[from:]; !slices.Contains(statements, tailFlush) || slices.ContainsFunc(statements, isGraphSeal) {
		t.Fatalf("while T1 waits, its trace holds %q; want its flush of the tail and no seal", statements)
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
	requireCommitTail(t, trace.statements()[from:], "commit", tailFlush)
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
		at := requireCommitTail(t, statements, "commit", flushOf([2]string{"flush_pinned", "step_group"}))
		if at == 0 || statements[at-1] != step {
			t.Fatalf("the BeforeCommit step did not run just before the pinned transaction's flush and seal: %q", statements)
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

// flushOf is the flush statement that names groups, each a schema and a constraint, in that order,
// each quoted as an identifier.
func flushOf(groups ...[2]string) string {
	names := make([]string, len(groups))
	for index, group := range groups {
		names[index] = `"` + group[0] + `"."` + group[1] + `"`
	}
	return "set constraints " + strings.Join(names, ", ") + " immediate"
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
	batch := NewWriteBatch(ctx)
	batch.RegisterGraphNode("person", node)
	if len(writes) == 0 {
		writes = []string{"select 1"}
	}
	for _, write := range writes {
		batch.Queue("", write)
	}
	return batch.Send(ctx, tx)
}

// requireCommitTail fails t unless statements, one transaction's statements in the order they
// started, end with its commit path as flushDeferredGroups and the seal send it: a group read, then
// each of flushes followed by another read, then the seal, then end, the COMMIT or the PREPARE;
// and unless they hold no other SET CONSTRAINTS. It returns the index of the tail's first
// statement, the group read.
func requireCommitTail(t *testing.T, statements []string, end string, flushes ...string) int {
	t.Helper()
	reads := []string{graphDeferredGroupsStatement}
	for _, flush := range flushes {
		reads = append(reads, flush, graphDeferredGroupsStatement)
	}
	at := len(statements) - len(reads) - 2
	if at < 0 || !slices.Equal(statements[at:at+len(reads)], reads) || !isGraphSeal(statements[len(statements)-2]) || statements[len(statements)-1] != end {
		t.Fatalf("the commit path sent %q; want it to end with the group reads around the flushes %q, then the seal, then %q", statements, flushes, end)
	}
	sent := 0
	for _, statement := range statements {
		if isFlush(statement) {
			sent++
		}
	}
	if sent != len(flushes) {
		t.Fatalf("the transaction sent %d SET CONSTRAINTS statements; want only the flushes %q: %q", sent, flushes, statements)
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
