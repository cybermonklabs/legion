package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type itemMarkTrace struct {
	mu   sync.Mutex
	sent []string
}

func (s *itemMarkTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, data.SQL)
	return ctx
}

func (s *itemMarkTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *itemMarkTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, query := range data.Batch.QueuedQueries {
		s.sent = append(s.sent, query.SQL)
	}
	return ctx
}

func (s *itemMarkTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *itemMarkTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *itemMarkTrace) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

const (
	marksFirstItem  = `update issues set title = title || ' changed' where key = 'KEYCASE-1'`
	marksSecondItem = `update issues set title = title || ' changed' where key = 'KEYCASE-2'`
	marksNothing    = `select pg_current_xact_id_if_assigned() is not null`
)

type itemMarkBoundary struct {
	database *Store
	requests *Pool
	trace    *itemMarkTrace
	ctx      context.Context
}

func newItemMarkBoundary(t *testing.T) itemMarkBoundary {
	t.Helper()
	trace := &itemMarkTrace{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.Tracer = trace
	})
	seedContentProjects(t, database)
	changeRow(t, database, `insert into pull_request_item_claim_marks(repo,number,head_sha) values ('acme/other-writer',99,'other-head')`)
	changeRow(t, database, `create function item_mark_boundary() returns trigger language plpgsql security definer
		set search_path = pg_catalog, public, pg_temp as $$ begin
		insert into pull_request_item_claim_marks(repo,number,head_sha) values ('acme/own-writer',new.number,'own-head-'||new.number); return new; end $$;
		revoke all on function item_mark_boundary() from public;
		create trigger item_mark_boundary after update on issues for each row execute function item_mark_boundary()`)
	requests, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requests.Close)
	ctx := WithViewer(poolguard.WithTransactionTracking(t.Context()),
		Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}, Open: true})
	return itemMarkBoundary{database: database, requests: requests, trace: trace, ctx: ctx}
}

func (b itemMarkBoundary) hideAProject(t *testing.T) {
	t.Helper()
	changeRow(t, b.database, `update projects set visibility = 'private' where key = 'SEEDB'`)
}

func (b itemMarkBoundary) batch(statements ...string) error {
	batch := &pgx.Batch{}
	for _, sql := range statements {
		batch.Queue(sql)
	}
	return b.requests.SendBatch(b.ctx, batch).Close()
}

func (b itemMarkBoundary) requireMarks(t *testing.T, own, other, settled int) {
	t.Helper()
	var gotOwn, gotOther, gotSettled int
	if err := b.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from pull_request_item_claim_marks where repo = 'acme/own-writer'),
		(select count(*) from pull_request_item_claim_marks where repo = 'acme/other-writer'),
		(select count(*) from pull_request_item_heads where repo = 'acme/own-writer')`).Scan(&gotOwn, &gotOther, &gotSettled); err != nil {
		t.Fatal(err)
	}
	if gotOwn != own || gotOther != other || gotSettled != settled {
		t.Fatalf("own marks=%d other marks=%d own settled items=%d, want %d, %d and %d", gotOwn, gotOther, gotSettled, own, other, settled)
	}
}

func TestASettlementThatOnlyRanOutOfTimeIsNoFailure(t *testing.T) {
	t.Parallel()
	late := fmt.Errorf("settle acme/late#1: %w", context.DeadlineExceeded)
	stopped := fmt.Errorf("settle acme/stopped#2: %w", context.Canceled)
	broken := errors.New("settle acme/broken#3: a broken item")
	for _, tc := range []struct {
		name  string
		err   error
		ended bool
	}{
		{"the deadline", late, true},
		{"a cancel", stopped, true},
		{"several ended items", errors.Join(late, errors.Join(stopped, late)), true},
		{"a broken item", broken, false},
		{"a broken item, then the deadline", errors.Join(broken, late), false},
		{"a broken item in an inner join", errors.Join(late, errors.Join(broken, stopped)), false},
	} {
		if ended := endedAlone(tc.err); ended != tc.ended {
			t.Errorf("%s: the settlement only ran out of time: %t, want %t", tc.name, ended, tc.ended)
		}
	}
}

func TestItemClaimMarksRequestBoundariesSettleOnlyTheirCommittedWrites(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name    string
		settled int
		write   func(b itemMarkBoundary) error
	}{
		{"statement", 1, func(b itemMarkBoundary) error {
			_, err := b.requests.Exec(b.ctx, marksFirstItem)
			return err
		}},
		{"statement with an argument", 1, func(b itemMarkBoundary) error {
			_, err := b.requests.Exec(b.ctx, `update issues set title = $1 where key = 'KEYCASE-1'`, "changed")
			return err
		}},
		{"statement that answers rows", 1, func(b itemMarkBoundary) error {
			rows, err := b.requests.Query(b.ctx, marksFirstItem+` returning key`)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}},
		{"batch", 1, func(b itemMarkBoundary) error { return b.batch(marksFirstItem) }},
		{"batch with two notices", 2, func(b itemMarkBoundary) error { return b.batch(marksFirstItem, marksNothing, marksSecondItem) }},
		{"transaction", 1, func(b itemMarkBoundary) error {
			return pgx.BeginFunc(b.ctx, b.requests, func(tx pgx.Tx) error {
				_, err := tx.Exec(b.ctx, marksFirstItem)
				return err
			})
		}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			b := newItemMarkBoundary(t)
			b.hideAProject(t)
			if err := mode.write(b); err != nil {
				t.Fatal(err)
			}
			b.requireMarks(t, 0, 1, mode.settled)
		})
	}
}

const marksThenDeadlock = `update issues set title = 'deadlock' where key = 'KEYCASE-2'`

// attemptWrites are the ways of a request's write, each with what a run of it that is stored leaves on its attempt.
var attemptWrites = []struct {
	name, stored string
	write        func(ctx context.Context, b itemMarkBoundary, statements ...string) error
}{
	{"batch", "a batch on the pool itself wrote", func(ctx context.Context, b itemMarkBoundary, statements ...string) error {
		b.ctx = ctx
		return b.batch(statements...)
	}},
	{"transaction", "a transaction that wrote committed", func(ctx context.Context, b itemMarkBoundary, statements ...string) error {
		return pgx.BeginFunc(ctx, b.requests, func(tx pgx.Tx) error {
			for _, sql := range statements {
				if _, err := tx.Exec(ctx, sql); err != nil {
					return err
				}
			}
			return nil
		})
	}},
}

// TestAWriteThatRanAgainSettlesTheMarksOfItsLastRunBesideItsAttempt: a deadlock ends the first run of a request's write after
// it had left a mark, and the second run is stored. One settlement takes the mark, which is the second run's. The attempt
// counts the stored write alone.
func TestAWriteThatRanAgainSettlesTheMarksOfItsLastRunBesideItsAttempt(t *testing.T) {
	t.Parallel()
	for _, mode := range attemptWrites {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			b := newItemMarkBoundary(t)
			b.hideAProject(t)
			changeRow(t, b.database, `create table settled_marks (writer xid8 not null, settlement xid8 not null)`)
			changeRow(t, b.database, `create function record_settled_mark() returns trigger language plpgsql security definer
				set search_path = public, pg_temp as $$ begin
				insert into settled_marks values (old.writer_xid, pg_current_xact_id()); return null; end $$;
				create trigger record_settled_mark after delete on pull_request_item_claim_marks for each row execute function record_settled_mark()`)
			changeRow(t, b.database, `create function deadlock_by_title() returns trigger language plpgsql as $$ begin
				raise exception 'deadlock detected' using errcode = 'deadlock_detected'; end $$;
				create trigger deadlock_by_title before update on issues for each row when (new.title = 'deadlock') execute function deadlock_by_title()`)

			ctx, first := WithAttempt(b.ctx)
			if err := mode.write(ctx, b, marksFirstItem, marksThenDeadlock); !ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("the first run ended with %v, want a deadlock", err)
			}
			b.requireMarks(t, 0, 1, 0)
			ctx, second := WithAttempt(b.ctx)
			if err := mode.write(ctx, b, marksFirstItem); err != nil {
				t.Fatal(err)
			}
			b.requireMarks(t, 0, 1, 1)
			if refused, stored := first.Refusals(), first.Durable(); len(refused) != 1 || len(stored) != 0 {
				t.Errorf("the first run met %v and stored %q, want one deadlock and nothing stored", refused, stored)
			}
			if refused, stored := second.Refusals(), second.Durable(); len(refused) != 0 || !slices.Equal(stored, []string{mode.stored}) {
				t.Errorf("the second run met %v and stored %q, want only %q", refused, stored, mode.stored)
			}
			var writers, settlements int
			if err := b.database.Pool.QueryRow(t.Context(), `select count(distinct writer), count(distinct settlement) from settled_marks`).Scan(&writers, &settlements); err != nil {
				t.Fatal(err)
			}
			if writers != 1 || settlements != 1 {
				t.Errorf("%d settlements took the marks of %d writers, want one settlement of the second run's", settlements, writers)
			}
		})
	}
}

// TestADeadlockOfASettlementIsNoneOfItsWrite: the settlement after a request's stored write ends in a deadlock. The write
// answers as stored, and its mark waits for the worker. On the write's attempt, the deadlock would be one of the write.
func TestADeadlockOfASettlementIsNoneOfItsWrite(t *testing.T) {
	t.Parallel()
	for _, mode := range attemptWrites {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			b := newItemMarkBoundary(t)
			b.hideAProject(t)
			changeRow(t, b.database, `create sequence settlements_refused; create function deadlock_settlement() returns trigger
				language plpgsql security definer set search_path = public, pg_temp as $$ begin
				perform nextval('settlements_refused'); raise exception 'deadlock detected' using errcode = 'deadlock_detected'; end $$;
				create trigger deadlock_settlement before delete on pull_request_item_claim_marks for each row execute function deadlock_settlement()`)

			ctx, attempt := WithAttempt(b.ctx)
			if err := mode.write(ctx, b, marksFirstItem); err != nil {
				t.Fatalf("the write whose settlement met a deadlock: %v, want it stored", err)
			}
			b.requireMarks(t, 1, 1, 0)
			var refused bool
			if err := b.database.Pool.QueryRow(t.Context(), `select is_called from settlements_refused`).Scan(&refused); err != nil || !refused {
				t.Fatalf("a settlement met the deadlock: %t (%v), want one", refused, err)
			}
			if refused, stored := attempt.Refusals(), attempt.Durable(); len(refused) != 0 || !slices.Equal(stored, []string{mode.stored}) {
				t.Errorf("the write met %v and stored %q, want only %q", refused, stored, mode.stored)
			}
		})
	}
}

func TestItemClaimMarksSettleWithTheirWriteOnlyWhileSomethingIsHidden(t *testing.T) {
	t.Parallel()
	for _, hides := range []struct {
		name         string
		change       string
		own, settled int
	}{
		{"nothing hidden", "", 1, 0},
		{"a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`, 0, 1},
	} {
		t.Run(hides.name, func(t *testing.T) {
			t.Parallel()
			b := newItemMarkBoundary(t)
			if hides.change != "" {
				changeRow(t, b.database, hides.change)
			}
			if err := b.batch(marksFirstItem); err != nil {
				t.Fatal(err)
			}
			b.requireMarks(t, hides.own, 1, hides.settled)
		})
	}
}

func TestItemClaimMarksAddNothingToARead(t *testing.T) {
	t.Parallel()
	b := newItemMarkBoundary(t)
	b.hideAProject(t)
	const withArgument = `select pg_current_xact_id_if_assigned() is not null where $1::boolean`
	settings := settingsSQL[asRequestRole]
	unassigned := func(t *testing.T, row pgx.Row) {
		t.Helper()
		var assigned bool
		if err := row.Scan(&assigned); err != nil || assigned {
			t.Fatalf("a read has a transaction id=%t error=%v", assigned, err)
		}
	}
	b.trace.take()

	batch := &pgx.Batch{}
	batch.Queue(marksNothing)
	batch.Queue(marksNothing)
	results := b.requests.SendBatch(b.ctx, batch)
	unassigned(t, results.QueryRow())
	unassigned(t, results.QueryRow())
	if err := results.Close(); err != nil {
		t.Fatal(err)
	}
	if sent, want := b.trace.take(), []string{settings, marksNothing, marksNothing}; !slices.Equal(sent, want) {
		t.Errorf("a batch of two reads sent %q, want %q", sent, want)
	}

	unassigned(t, b.requests.QueryRow(b.ctx, withArgument, true))
	if sent, want := b.trace.take(), []string{settings, withArgument}; !slices.Equal(sent, want) {
		t.Errorf("a read with an argument sent %q, want %q", sent, want)
	}

	for _, isolation := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead} {
		if err := pgx.BeginTxFunc(b.ctx, b.requests, pgx.TxOptions{IsoLevel: isolation, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			unassigned(t, tx.QueryRow(b.ctx, marksNothing))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		sent := b.trace.take()
		if len(sent) != 3 || !strings.HasPrefix(sent[0], "begin") || sent[1] != marksNothing || sent[2] != "commit" {
			t.Errorf("a %s read transaction sent %q, want its begin, its read and its commit", isolation, sent)
		}
	}
}

func TestItemClaimMarksThatRolledBackSettleNothingAndLeaveNothingOnTheConnection(t *testing.T) {
	t.Parallel()
	for _, undone := range []struct {
		name    string
		settled int
		write   func(t *testing.T, b itemMarkBoundary)
	}{
		{"a savepoint", 1, func(t *testing.T, b itemMarkBoundary) {
			if err := pgx.BeginFunc(b.ctx, b.requests, func(tx pgx.Tx) error {
				savepoint, err := tx.Begin(b.ctx)
				if err != nil {
					return err
				}
				if _, err := savepoint.Exec(b.ctx, marksFirstItem); err != nil {
					return err
				}
				if err := savepoint.Rollback(b.ctx); err != nil {
					return err
				}
				_, err = tx.Exec(b.ctx, marksSecondItem)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"a savepoint alone", 0, func(t *testing.T, b itemMarkBoundary) {
			if err := pgx.BeginFunc(b.ctx, b.requests, func(tx pgx.Tx) error {
				savepoint, err := tx.Begin(b.ctx)
				if err != nil {
					return err
				}
				if _, err := savepoint.Exec(b.ctx, marksFirstItem); err != nil {
					return err
				}
				return savepoint.Rollback(b.ctx)
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"a transaction", 0, func(t *testing.T, b itemMarkBoundary) {
			tx, err := b.requests.Begin(b.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(b.ctx, marksFirstItem); err != nil {
				t.Fatal(err)
			}
			if err := tx.Rollback(b.ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"a batch that fails after its notice", 0, func(t *testing.T, b itemMarkBoundary) {
			const fails = `select 1 / 0`
			b.trace.take()
			if err := b.batch(marksFirstItem, fails); err == nil {
				t.Fatal("the batch did not fail")
			}
			if sent, want := b.trace.take(), []string{settingsSQL[asRequestRole], marksFirstItem, fails}; !slices.Equal(sent, want) {
				t.Errorf("a failed batch sent %q, want %q", sent, want)
			}
		}},
	} {
		t.Run(undone.name, func(t *testing.T) {
			t.Parallel()
			b := newItemMarkBoundary(t)
			b.hideAProject(t)
			undone.write(t, b)
			b.trace.take()
			if err := b.batch(marksNothing); err != nil {
				t.Fatal(err)
			}
			if sent, want := b.trace.take(), []string{settingsSQL[asRequestRole], marksNothing}; !slices.Equal(sent, want) {
				t.Errorf("the next batch on the connection sent %q, want %q", sent, want)
			}
			b.requireMarks(t, 0, 1, undone.settled)
		})
	}
}

// A build from before the marks has no handler for the notice. Its writes still wake the worker, which settles them.
func TestItemClaimMarksOfABuildThatIgnoresTheNoticeWaitForTheWorker(t *testing.T) {
	t.Parallel()
	b := newItemMarkBoundary(t)
	b.hideAProject(t)
	ctx := testwait.Context(t)
	listener, err := b.database.Pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close(context.WithoutCancel(ctx)) }()
	if _, err := listener.Exec(ctx, `listen `+ItemClaimMarksChannel); err != nil {
		t.Fatal(err)
	}
	changeRow(t, b.database, marksFirstItem)
	if _, err := listener.WaitForNotification(ctx); err != nil {
		t.Fatalf("wait for the notification that wakes the worker: %v", err)
	}
	b.requireMarks(t, 1, 1, 0)
	if err := b.database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	b.requireMarks(t, 0, 0, 1)
}
