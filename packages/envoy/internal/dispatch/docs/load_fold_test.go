package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitingForAFoldSlot(id uint64) (string, bool) {
	trace, live := goroutinetest.Trace(id)
	if !live {
		return trace, false
	}
	state, frames, _ := strings.Cut(trace, "\n")
	if !strings.Contains(state, " [select") {
		return trace, false
	}
	for _, frame := range strings.Split(frames, "\n") {
		if strings.HasPrefix(frame, "\t") || strings.HasPrefix(frame, "runtime.") {
			continue
		}
		return trace, strings.Contains(frame, ".(*PgVersioned).foldRead(")
	}
	return trace, false
}

type waitBounds struct {
	mu         sync.Mutex
	statements []boundedStatement
}

type boundedStatement struct {
	sql      string
	deadline time.Time
	left     time.Duration
	conn     *pgx.Conn
	settled  bool
}

func (w *waitBounds) record(ctx context.Context, conn *pgx.Conn, statements ...string) {
	deadline, bounded := ctx.Deadline()
	var left time.Duration
	if bounded {
		left = time.Until(deadline)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, sql := range statements {
		w.statements = append(w.statements, boundedStatement{sql: sql, deadline: deadline, left: left, conn: conn})
	}
}

func (w *waitBounds) settle(conn *pgx.Conn) {
	if conn.PgConn().TxStatus() != 'I' {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.statements {
		if w.statements[i].conn == conn {
			w.statements[i].settled = true
		}
	}
}

func (w *waitBounds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.record(ctx, conn, data.SQL)
	return ctx
}

func (w *waitBounds) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	w.settle(conn)
}

func (w *waitBounds) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, 0, len(data.Batch.QueuedQueries))
	for _, queued := range data.Batch.QueuedQueries {
		statements = append(statements, queued.SQL)
	}
	w.record(ctx, conn, statements...)
	return ctx
}

func (*waitBounds) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (w *waitBounds) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	w.settle(conn)
}

func (w *waitBounds) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.statements)
}

func (w *waitBounds) earlyEnd(since int, notBefore time.Time) string {
	lift := strings.Join(strings.Fields(store.LiftDefaultStatementTimeout), " ")
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, statement := range w.statements[since:] {
		sql := strings.Join(strings.Fields(statement.sql), " ")
		lower := strings.ToLower(sql)
		bounds := strings.Contains(lower, "lock_timeout") || strings.Contains(lower, "statement_timeout")
		ended := statement.settled && (strings.HasPrefix(lower, "set local ") || (strings.Contains(lower, "set_config(") && strings.HasSuffix(lower, ", true)")))
		if bounds && sql != lift && !ended {
			return fmt.Sprintf("set a session timeout (%q)", sql)
		}
		if !statement.deadline.IsZero() && (notBefore.IsZero() || statement.deadline.Before(notBefore)) {
			return fmt.Sprintf("ran a statement under a deadline %s away (%q)", statement.left.Round(time.Millisecond), sql)
		}
	}
	return ""
}

func requireSessionTimeouts(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, what string, statement time.Duration) {
	t.Helper()
	var lock string
	var milliseconds int64
	if err := pool.QueryRow(context.Background(), `select current_setting('lock_timeout'), (select setting::bigint from pg_settings where name = 'statement_timeout')`).Scan(&lock, &milliseconds); err != nil {
		t.Fatalf("read the lock_timeout and statement_timeout of %s: %v", what, err)
	}
	if started := time.Duration(milliseconds) * time.Millisecond; lock != "0" || started != statement {
		t.Fatalf("%s starts with lock_timeout %s and statement_timeout %s, want lock_timeout off and statement_timeout %s", what, lock, started, statement)
	}
}

func idleInTransaction(t *testing.T, database *store.Store) int {
	t.Helper()
	var sessions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database() and state = 'idle in transaction'
	`).Scan(&sessions); err != nil {
		t.Fatalf("count the sessions idle in a transaction: %v", err)
	}
	return sessions
}

type givenRows struct {
	pgx.Rows
	updates [][]byte
	given   int
}

func (r *givenRows) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if !strings.Contains(sql, readsStoredUpdates) {
		return &givenRows{}, nil
	}
	return &givenRows{updates: r.updates}, nil
}

func (r *givenRows) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

func (r *givenRows) Next() bool {
	r.given++
	return r.given <= len(r.updates)
}

func (r *givenRows) Scan(dest ...any) error {
	*dest[0].(*int64), *dest[1].(*[]byte) = int64(r.given), r.updates[r.given-1]
	return nil
}

func (r *givenRows) Err() error { return nil }

func (r *givenRows) Close() {}

func TestNoDecodingOfAStoredDocumentStartsOnceItsReadHasEnded(t *testing.T) {
	t.Parallel()
	writer := newProofHistory(t, 103)
	first, second := writer.write("First.\n"), writer.write("First.\n\nSecond.\n")
	for _, source := range []struct {
		name string
		of   func(ctx context.Context) updateSource
	}{
		{"a query's", func(ctx context.Context) updateSource {
			return storedUpdates(ctx, &givenRows{updates: [][]byte{first, second}}, "room", 2, nil)
		}},
		{"the buffered", func(ctx context.Context) updateSource { return memoryUpdates(ctx, [][]byte{first, second}) }},
	} {
		for last := 1; last <= 2; last++ {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			handed := 0
			err := source.of(ctx)(func([]byte) error {
				if handed++; handed == last {
					cancel()
				}
				return nil
			})
			if handed != last || !errors.Is(err, context.Canceled) {
				t.Errorf("%s rows of a read that ended with row %d of two handed out %d and answered %v, want %d and %v", source.name, last, handed, err, last, context.Canceled)
			}
		}
	}
	for _, ended := range []struct {
		when    string
		updates [][]byte
	}{
		{"before its fold was read back", [][]byte{first, second}},
		{"before its only update was decoded", [][]byte{{0xff}}},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rows := memoryUpdates(context.Background(), ended.updates)
		doc, err := documentThrough(ctx, nil, "room", 2, func(use func([]byte) error) error {
			defer cancel()
			return rows(use)
		}, maxUpdateItems)
		if doc != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("the read of a stored document that ended %s gave a document: %t, and %v, want none and %v", ended.when, doc != nil, err, context.Canceled)
		}
	}
}

func roomLoadService(t *testing.T) (*Service, *PgVersioned, *roomDecodes) {
	t.Helper()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: versioned, Events: events.NewBroker(), Settle: time.Hour})
	decodes := &roomDecodes{states: make(map[string][][]byte)}
	service.bootstrapping = decodes.decoded
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(testwait.Context(t))
	})
	return service, versioned, decodes
}

type roomDecodes struct {
	mu     sync.Mutex
	states map[string][][]byte
}

func (d *roomDecodes) decoded(room string, state []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.states[room] = append(d.states[room], state)
}

func (d *roomDecodes) of(room string) [][]byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([][]byte(nil), d.states[room]...)
}

// If this test fails because it is brittle, delete it.
func TestARoomLoadDecodesItsStoredStateOnceInTheRoom(t *testing.T) {
	t.Parallel()
	service, versioned, decodes := roomLoadService(t)
	ctx := context.Background()
	writer := crdt.New(crdt.WithClientID(7))
	written := writer.GetText("t")
	var folded [][]byte
	for _, edit := range []func(*crdt.Transaction){
		func(txn *crdt.Transaction) { written.Insert(txn, 0, "base", nil) },
		func(txn *crdt.Transaction) { written.Insert(txn, 4, " gone", nil) },
		func(txn *crdt.Transaction) { written.Delete(txn, 4, 5) },
		func(txn *crdt.Transaction) { written.Insert(txn, 4, " kept", nil) },
	} {
		before := writer.StateVector()
		writer.Transact(edit)
		folded = append(folded, crdt.EncodeStateAsUpdateV1(writer, before))
	}

	for _, test := range []struct {
		name string
		rows [][]byte
		text string
	}{
		{"one stored row", folded[:1], "base"},
		{"a folded log", folded, "base kept"},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactID := createDocument(t, service.store, "history")
			appendUpdates(t, versioned, artifactID, test.rows...)
			stored, err := versioned.Load(ctx, artifactID)
			if err != nil {
				t.Fatalf("load the stored state: %v", err)
			}
			if len(test.rows) == 1 && !bytes.Equal(stored.Update, test.rows[0]) {
				t.Fatalf("the store loaded %d bytes of one row, want the %d-byte row as stored", len(stored.Update), len(test.rows[0]))
			}
			adapter := &servicePersistenceAdapter{store: versioned, service: service}
			if handed, err := adapter.LoadDoc(artifactID); err != nil || len(handed) != 0 {
				t.Fatalf("LoadDoc handed ygo %d bytes (%v), want none", len(handed), err)
			}
			if kept := service.takeLoadedState(artifactID); !bytes.Equal(kept, stored.Update) {
				t.Fatalf("LoadDoc kept %d bytes for the room's load hook, want the %d-byte stored state", len(kept), len(stored.Update))
			}

			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			live := service.srv.GetDoc(artifactID)
			if live == nil {
				t.Fatal("the room loaded no document")
			}
			if got := live.GetText("t").ToString(); got != test.text {
				t.Fatalf("the room reads %q, want %q", got, test.text)
			}
			if states := decodes.of(artifactID); len(states) != 1 || !bytes.Equal(states[0], stored.Update) {
				t.Fatalf("the room's load decoded %d states, want the stored state decoded once", len(states))
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARoomWhoseHistoryDoesNotDecodeFailsFromTheRoomsOwnDecode(t *testing.T) {
	t.Parallel()
	service, versioned, decodes := roomLoadService(t)
	shrinkPendingItems(t, service, versioned)
	ctx := context.Background()
	evicting := make(chan string, 1)
	release := make(chan struct{}, 1)
	finished := make(chan struct{})
	service.beforeFailedEviction = func(room string) {
		evicting <- room
		select {
		case <-release:
		case <-finished:
		}
	}
	testcleanup.Add(t, func() { close(finished) })
	unfoldable, _ := unfoldableHistory()
	merged, err := crdt.MergeUpdatesV1(unfoldable...)
	if err != nil {
		t.Fatalf("merge the unfoldable log: %v", err)
	}

	for _, test := range []struct {
		name  string
		store func(t *testing.T, artifactID string)
	}{
		{"one stored row", func(t *testing.T, artifactID string) {
			if _, err := service.store.Pool.Exec(ctx, `
				insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)
			`, artifactID, merged); err != nil {
				t.Fatalf("store the row: %v", err)
			}
		}},
		{"a log served merged", func(t *testing.T, artifactID string) {
			appendUpdates(t, versioned, artifactID, unfoldable...)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactID := createDocument(t, service.store, "unloadable")
			test.store(t, artifactID)
			stored, err := versioned.Load(ctx, artifactID)
			if err != nil {
				t.Fatalf("load the stored state: %v", err)
			}
			if !bytes.Equal(stored.Update, merged) {
				t.Fatalf("the store loaded %d bytes, want the %d-byte merge", len(stored.Update), len(merged))
			}
			want := validateUpdate(stored.Update, service.maxPendingItems)
			if want == nil {
				t.Fatal("the stored state decodes, so nothing here is tested")
			}

			for access := 1; access <= 2; access++ {
				err := service.warmLiveDocument(ctx, artifactID)
				if !wrapsDecodeError(err, want) {
					t.Fatalf("access %d: the room's load = %v, want the decode's error %q", access, err, want)
				}
				if room := testwait.Receive(t, fmt.Sprintf("access %d: the room that cannot load to fail", access), evicting); room != artifactID {
					t.Fatalf("access %d: failed room %s, want %s", access, room, artifactID)
				}
				state := service.lockExistingState(artifactID)
				if state == nil {
					t.Fatalf("access %d: the failed room has no record", access)
				}
				cause := state.failed
				service.unlockState(artifactID, state)
				if cause == nil || cause.Error() != want.Error() || errors.Is(cause, crdt.ErrInvalidUpdate) != errors.Is(want, crdt.ErrInvalidUpdate) {
					t.Fatalf("access %d: the room failed for %v, want the decode's error %q", access, cause, want)
				}
				if !errors.Is(err, cause) {
					t.Fatalf("access %d: the caller got %v, not the failure the room recorded", access, err)
				}
				if failure := service.roomFailure(artifactID); !errors.Is(failure, ErrServiceUnavailable) || !errors.Is(failure, cause) {
					t.Fatalf("access %d: the room's failure = %v, want ErrServiceUnavailable for the decode's error", access, failure)
				}
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatalf("access %d: a room that did not load is served", access)
				}
				release <- struct{}{}
				recovered, cancel := context.WithTimeout(ctx, recoveryBound)
				err = service.awaitRoomRecovery(recovered, artifactID)
				cancel()
				if err != nil {
					t.Fatalf("access %d: the failed room's eviction: %v", access, err)
				}
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatalf("access %d: a room that did not load is served after its eviction", access)
				}
				if states := decodes.of(artifactID); len(states) != access || !bytes.Equal(states[access-1], stored.Update) {
					t.Fatalf("access %d: the room's loads decoded %d states, want the stored state once per access", access, len(states))
				}
			}
		})
	}
}

func wrapsDecodeError(err, want error) bool {
	if err == nil {
		return false
	}
	if err.Error() == want.Error() {
		return errors.Is(err, crdt.ErrInvalidUpdate) == errors.Is(want, crdt.ErrInvalidUpdate)
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return wrapsDecodeError(wrapped.Unwrap(), want)
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			if wrapsDecodeError(each, want) {
				return true
			}
		}
	}
	return false
}
