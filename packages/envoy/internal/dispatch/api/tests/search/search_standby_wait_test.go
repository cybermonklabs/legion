//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const standbyRestTable = `create table standby_rest (pad text)`

func tellPrimary(t *testing.T, primary *store.Store) {
	t.Helper()
	if err := writeRestOfTheLog(t.Context(), primary.Pool); err != nil {
		t.Fatal(err)
	}
}

func halfWrittenPosition(t *testing.T, primary *store.Store) (position string, end func()) {
	t.Helper()
	tellPrimary(t, primary)
	tx, err := primary.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the write that stops: %v", err)
	}
	end = func() {
		t.Helper()
		if err := tx.Rollback(context.WithoutCancel(t.Context())); err != nil {
			t.Fatalf("end the write that stopped: %v", err)
		}
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	var from string
	if err := tx.QueryRow(t.Context(), `select pg_current_wal_insert_lsn()::text`).Scan(&from); err != nil {
		t.Fatalf("read where the write begins: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `insert into standby_rest select repeat(md5(random()::text), 1 + (random() * 9)::int) from generate_series(1, 200)`); err != nil {
		t.Fatalf("write rows and stop: %v", err)
	}
	testwait.Until(t, "the primary to flush its log up to the end of a page and no further", func() (string, bool) {
		var half bool
		if err := primary.Pool.QueryRow(t.Context(), `select flushed::text,
			flushed > $1::text::pg_lsn and pg_current_wal_insert_lsn() > flushed and mod(flushed - '0/0'::pg_lsn, current_setting('wal_block_size')::numeric) = 0
			from pg_current_wal_flush_lsn() flushed`, from).Scan(&position, &half); err != nil {
			t.Fatalf("read how far the primary's log is flushed: %v", err)
		}
		return position, half
	})
	return position, end
}

func staysBehind(t *testing.T, primary, standby *store.Store, position string) bool {
	t.Helper()
	testwait.Span(t, 100*time.Millisecond, "the standby is a process of its own, and only its position tells how far it is; that it goes no further has no effect to wait for")
	var replayed bool
	if err := standby.Pool.QueryRow(t.Context(), replayedPositionQuery, position).Scan(&replayed); err != nil {
		t.Fatalf("read the position that the standby replayed: %v", err)
	}
	flushed, err := flushedPosition(t.Context(), primary.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return !replayed && flushed == position
}

// TestAWaitForAStandbyMakesThePrimaryWriteTheRestOfItsLog holds the wait for a standby to its rule.
// A primary that stops in the middle of a write has flushed its log up to the end of a page, which
// can lie inside a record, and a standby stays behind that position until something else writes the
// rest. The wait asks for the rest once, with a message that no transaction and no table holds.
func TestAWaitForAStandbyMakesThePrimaryWriteTheRestOfItsLog(t *testing.T) {
	// Not parallel: a commit of another test writes the rest of the log that this test leaves unwritten.
	w := newStandbyWorld(t)
	issue := apitest.CreateSearchIssue(t, w.handler, "HOME", "Quillwort ledger", "")
	apitest.DrainSearchItems(t, t.Context(), w.primary)
	apitest.SeedExec(t, w.primary, "the table of the write that stops", standbyRestTable)
	told := &storetest.StatementRecorder{}
	asked := storetest.Reopened(t, w.primary, func(config *pgxpool.Config) { config.ConnConfig.Tracer = told })
	w.standby = startStandby(t, w.primary).open(t, w.sent)

	const want = 5
	behind := 0
	for try := 0; try < 4*want && behind < want; try++ {
		position, end := halfWrittenPosition(t, w.primary)
		if staysBehind(t, w.primary, w.standby, position) {
			behind++
			from := len(told.Statements())
			if err := awaitReplay(testwait.Context(t), asked.Pool, w.standby.Pool, position); err != nil {
				t.Fatal(err)
			}
			if sent := told.Statements()[from:]; !slices.Equal(sent, []string{restOfTheLogQuery}) {
				t.Fatalf("a wait for %s, which lies inside a record, sent the primary %q, want the one message", position, sent)
			}
		}
		end()
	}
	if behind < want {
		t.Fatalf("control: the standby stayed behind a half written record in %d tries, want %d", behind, want)
	}

	before, cost := w.found(t, w.standby, "quillwort"), int64(0)
	for range want {
		if err := pgx.BeginFunc(t.Context(), w.primary.Pool, func(tx pgx.Tx) error {
			var bytes int64
			var identified bool
			if err := tx.QueryRow(t.Context(), `with began as materialized (select pg_current_wal_insert_lsn() as position),
				told as materialized (select pg_logical_emit_message(false, 'dispatch', '', true) as position from began)
				select (pg_current_wal_insert_lsn() - began.position)::bigint, pg_current_xact_id_if_assigned() is not null from began, told`).Scan(&bytes, &identified); err != nil {
				return err
			}
			if identified {
				t.Error("the message gave its transaction an id, so a standby's snapshot would change")
			}
			if cost == 0 || bytes < cost {
				cost = bytes
			}
			return nil
		}); err != nil {
			t.Fatalf("send the primary the message: %v", err)
		}
	}
	if cost > 128 {
		t.Errorf("the message costs %d bytes of log, want no more than 128", cost)
	}
	if err := awaitReplay(testwait.Context(t), w.primary.Pool, w.standby.Pool, w.position(t)); err != nil {
		t.Fatal(err)
	}
	if after := w.found(t, w.standby, "quillwort"); !slices.Equal(before, []string{issue}) || !slices.Equal(after, before) {
		t.Errorf("a search on the standby answers %v before the messages and %v after them, want %v both times", before, after, issue)
	}
}

type replayEnd struct {
	err  error
	lost bool
}

type replayEnds struct {
	mu     sync.Mutex
	before func(conn *pgx.Conn, sql string)
	first  *replayEnd
}

func (e *replayEnds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	e.mu.Lock()
	before := e.before
	e.mu.Unlock()
	if before != nil {
		before(conn, data.SQL)
	}
	return ctx
}

func (e *replayEnds) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	refused, answered := errors.AsType[*pgconn.PgError](data.Err)
	if lost := conn.IsClosed(); lost || answered && refused.Code == pgerrcode.SerializationFailure {
		e.mu.Lock()
		if e.first == nil {
			e.first = &replayEnd{err: data.Err, lost: lost}
		}
		e.mu.Unlock()
	}
}

func (e *replayEnds) ended() *replayEnd {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.first
}

func (e *replayEnds) hold(before func(conn *pgx.Conn, sql string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.before, e.first = before, nil
}

type standbyTries struct {
	onStandby, answer *httptest.ResponseRecorder
	ended             *replayEnd
}

func (w *standbyWorld) searchWithOneMoreTry(ends *replayEnds, words string) standbyTries {
	tries := standbyTries{onStandby: w.serve(words)}
	tries.answer, tries.ended = tries.onStandby, ends.ended()
	if tries.ended != nil && words == "" {
		w.serveFrom(w.primary)
		tries.answer = w.serve(words)
	}
	return tries
}

func (w *standbyWorld) untilOnStandby(t *testing.T, what, query string, pid uint32) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		var holds bool
		if err := w.standby.Pool.QueryRow(t.Context(), query, pid).Scan(&holds); err != nil {
			t.Fatalf("ask the standby for %s: %v", what, err)
		}
		return holds
	})
}

func (w *standbyWorld) lockSearchItems(t *testing.T) (unlock func()) {
	t.Helper()
	tx, err := w.primary.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock of search_items: %v", err)
	}
	unlock = func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }
	testcleanup.Add(t, unlock)
	if _, err := tx.Exec(t.Context(), `lock table search_items in access exclusive mode`); err != nil {
		t.Fatalf("lock search_items: %v", err)
	}
	tellPrimary(t, w.primary)
	if err := awaitReplay(testwait.Context(t), w.primary.Pool, w.standby.Pool, w.position(t)); err != nil {
		t.Fatal(err)
	}
	return unlock
}

func (w *standbyWorld) searchThatReplayEnds(t *testing.T, ends *replayEnds, words string, row int, running bool) standbyTries {
	t.Helper()
	reached, proceed := make(chan uint32, 1), make(chan struct{})
	var held, released sync.Once
	release := func() { released.Do(func() { close(proceed) }) }
	testcleanup.Add(t, release)
	ends.hold(func(conn *pgx.Conn, sql string) {
		if conn.PgConn().TxStatus() == 'T' && strings.Contains(sql, "bm25_probe") {
			held.Do(func() {
				reached <- conn.PgConn().PID()
				<-proceed
			})
		}
	})
	w.serveFrom(w.standby)
	defer w.serveFrom(w.primary)
	answered := make(chan standbyTries, 1)
	go func() { answered <- w.searchWithOneMoreTry(ends, words) }()
	pid := testwait.Receive(t, "the search on the standby to come to its keywords", reached)
	apitest.SeedExec(t, w.primary, "a row deleted after the search began", `delete from standby_gone where id = $1`, row)
	unlock := func() {}
	if running {
		unlock = w.lockSearchItems(t)
		release()
		w.untilOnStandby(t, "the search to wait for search_items", `select exists (select from pg_locks where pid = $1 and not granted)`, pid)
	}
	if _, err := w.primary.Pool.Exec(t.Context(), `vacuum standby_gone`); err != nil {
		t.Fatalf("remove the deleted row: %v", err)
	}
	tellPrimary(t, w.primary)
	if running {
		testwait.Eventually(t, "the replay to end the search", func() bool { return ends.ended() != nil })
		unlock()
	} else {
		w.untilOnStandby(t, "the replay to end the search's connection", `select not exists (select from pg_stat_activity where pid = $1)`, pid)
		release()
	}
	return testwait.Receive(t, "the search's answer", answered)
}

// TestASearchThatReplayEndsOnAStandbyIsAnsweredByItsPrimary holds a search to one more try. The
// replay ends a search that still sees a row which the primary has removed, once the search has held
// it up for max_standby_streaming_delay: its statement is canceled, or its connection is closed where no statement
// runs. The same search, sent to the primary, is answered as any other.
func TestASearchThatReplayEndsOnAStandbyIsAnsweredByItsPrimary(t *testing.T) {
	t.Parallel()
	w := newStandbyWorld(t)
	issue := apitest.CreateSearchIssue(t, w.handler, "HOME", "Quillwort ledger", "")
	apitest.DrainSearchItems(t, t.Context(), w.primary)
	apitest.SeedExec(t, w.primary, "rows to delete", `create table standby_gone as select id from generate_series(1, 10) id`)
	ends := &replayEnds{}
	w.standby = startStandby(t, w.primary).open(t, ends)
	for at, c := range []struct {
		name    string
		running bool
	}{{"while a statement runs", true}, {"between two statements", false}} {
		t.Run(c.name, func(t *testing.T) {
			tries := w.searchThatReplayEnds(t, ends, "quillwort", at+1, c.running)
			if tries.ended == nil || tries.ended.lost == c.running || tries.onStandby.Code != http.StatusInternalServerError {
				t.Fatalf("control: the search on the standby answers %d and ended with %+v, want %d, and its connection lost %t",
					tries.onStandby.Code, tries.ended, http.StatusInternalServerError, !c.running)
			}
			t.Logf("the replay ended the search with: %v", tries.ended.err)
			if got := foundIn(t, "quillwort", tries.answer); !slices.Equal(got, []string{issue}) {
				t.Errorf("the search that the replay ended, sent once more to the primary, answers %v, want %v", got, issue)
			}
		})
	}
}
