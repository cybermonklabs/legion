package outbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheFormsWriteIsOneTransactionInsideTheGate(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	trace := &statementTracer{}
	deps := scene.outbox.deps
	deps.Store = tracedStore(t, scene.database, trace)
	deps.lanes = newLanes(func() {})
	if _, stopped, _, err := readBatch(t.Context(), deps); err != nil || stopped {
		t.Fatalf("read the batch: stopped=%t error=%v", stopped, err)
	}
	ids := eventMessageIDs(written)
	forms := readMessageIDRows(t, scene.database, ids)
	waiting := make(chan struct{})
	deps.lanes.afterGateWait = sync.OnceFunc(func() { close(waiting) })
	gateHeld := make(chan bool, 1)
	unseen := make(chan error, 1)
	deps.beforeFormsCommit = func() {
		free := deps.lanes.statements.TryLock()
		if free {
			deps.lanes.statements.Unlock()
		}
		gateHeld <- !free
		seen, err := readMessageIDForms(context.Background(), scene.database, ids)
		for id, row := range seen {
			if err == nil && row.form != idFormUnset {
				err = fmt.Errorf("another connection reads event %d's form %d before the forms' write commits", id, row.form)
			}
		}
		unseen <- err
	}
	deps.lanes.lock()
	unlock := sync.OnceFunc(deps.lanes.unlock)
	defer unlock()
	before := len(trace.matching())
	done := make(chan error, 1)
	go func() {
		_, err := recordForms(context.Background(), deps, scene.outbox.instance, forms)
		done <- err
	}()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("recordForms returned (%v) without waiting for the statement gate the test holds", err)
	case <-testwait.Context(t).Done():
		t.Fatal("recordForms neither waited for the statement gate nor returned")
	}
	if got := trace.matching()[before:]; len(got) != 0 {
		t.Fatalf("the forms' write sent %+v while the test held the statement gate", got)
	}
	unlock()
	if !testwait.Receive(t, "the forms' write reaching its commit", gateHeld) {
		t.Fatal("the forms' write let the statement gate go before its commit")
	}
	if err := testwait.Receive(t, "the forms' write", done); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "another connection's read of the forms before their commit", unseen); err != nil {
		t.Fatal(err)
	}
	assertMessageIDForms(t, scene.database, ids, idFormNew)
}

func TestAFormsWriteThatSkipsOrIsRefusedSendsNothingOfItsRows(t *testing.T) {
	t.Parallel()
	t.Run("another holder's open write records the rows first", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		ids := eventMessageIDs(written)
		forms := readMessageIDRows(t, scene.database, ids)
		first := scene.outbox
		firstWrite := backendMatching("update event_message_ids m set message_id_form")
		firstDeps := first.deps
		firstDeps.Store = tracedStore(t, scene.database, backendPIDTrace{firstWrite})
		updated, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		firstDeps.beforeFormsCommit = func() {
			close(updated)
			<-release
		}
		firstDone := make(chan error, 1)
		go func() {
			_, err := recordForms(context.Background(), firstDeps, first.instance, forms)
			firstDone <- err
		}()
		testwait.Receive(t, "the first holder's forms written and not committed", updated)
		lapseMessageIDHold(t, scene.database, first.instance)
		nextWrite := backendMatching("update event_message_ids m set message_id_form")
		nextDeps := first.deps
		nextDeps.Store = tracedStore(t, scene.database, backendPIDTrace{nextWrite})
		next := New(nextDeps)
		hold := takeMessageIDHold(t, next)
		if !hold.BuildNamed() {
			t.Fatal("a take from a holder of this build named no build")
		}
		type pass struct {
			batch batchResult
			err   error
		}
		passed := make(chan pass, 1)
		go func() {
			batch, err := scanBatch(context.Background(), next.deps, hold, next.instance)
			passed <- pass{batch, err}
		}()
		waitFor(t, "the next holder's forms' write waiting for the first's", func() bool {
			select {
			case got := <-passed:
				t.Fatalf("the next holder's pass ended (%+v) before its forms' write waited", got)
			default:
			}
			return backendWaitsOn(t, scene.database, nextWrite.pid.Load(), firstWrite.pid.Load())
		})
		unblock()
		if err := testwait.Receive(t, "the first holder's forms' commit", firstDone); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the next holder's pass", passed)
		if got.err != nil || !got.batch.blocked || got.batch.fenced || got.batch.sent != 0 {
			t.Fatalf("the pass whose forms' write skipped every row answered %+v, want it blocked with nothing sent", got)
		}
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the pass whose forms' write skipped its rows sent %d messages", len(messages))
		}
		assertMessageIDForms(t, scene.database, ids, idFormNew)
		scene.outbox = next
		held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
		defer held.Release()
		run := scene.scan(t)
		testwait.Receive(t, "the next pass's lane stored with its answer withheld", held.Held())
		run.await(t)
		held.Release()
		scene.makeDue(t)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormNew)
	})
	t.Run("the hold is another's", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		pending, stopped, _, err := readBatch(t.Context(), scene.outbox.deps)
		if err != nil || stopped {
			t.Fatalf("read the batch: stopped=%t error=%v", stopped, err)
		}
		holdRow(t, scene.database, uuid.New())
		got, err := publishBatch(t.Context(), scene.outbox.deps, unfenced{}, scene.outbox.instance, pending, false)
		if err != nil || !got.fenced || got.sent != 0 {
			t.Fatalf("the pass whose forms' write the hold refused answered %+v (%v), want it fenced with nothing sent", got, err)
		}
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the refused pass sent %d messages", len(messages))
		}
		assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormUnset)
	})
	t.Run("the holder's next pass sends the form the other recorded", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		forms := readMessageIDRows(t, scene.database, eventMessageIDs(written))
		first := scene.outbox
		firstWrite := backendMatching("update event_message_ids m set message_id_form")
		firstDeps := first.deps
		firstDeps.Store = tracedStore(t, scene.database, backendPIDTrace{firstWrite})
		updated, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		firstDeps.beforeFormsCommit = func() {
			close(updated)
			<-release
		}
		firstDone := make(chan error, 1)
		go func() {
			_, err := recordForms(context.Background(), firstDeps, first.instance, forms)
			firstDone <- err
		}()
		testwait.Receive(t, "the first holder's forms written and not committed", updated)
		lapseMessageIDHold(t, scene.database, first.instance)
		nextWrite := backendMatching("update event_message_ids m set message_id_form")
		statements := &statementTracer{}
		nextDeps := first.deps
		nextDeps.Store = tracedStore(t, scene.database, messageIDTraces{statements: statements, backends: backendPIDTrace{nextWrite}})
		next := New(nextDeps)
		stop := runOn(t, next)
		defer stop()
		waitFor(t, "the next holder's forms' write waiting for the first's", func() bool {
			return backendWaitsOn(t, scene.database, nextWrite.pid.Load(), firstWrite.pid.Load())
		})
		unblock()
		if err := testwait.Receive(t, "the first holder's forms' commit", firstDone); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the next holder publishing every event with no other wake", func() bool {
			for _, event := range written {
				if publishedAt(t, scene.database, event.ID) == nil {
					return false
				}
			}
			return true
		})
		scene.assertStored(t, written, "")
		scene.assertPublishedWithoutAttempts(t, written)
		assertMessageIDHeaders(t, scene, written, idFormNew)
		if got := len(statements.matching("update event_message_ids m set message_id_form")); got != 1 {
			t.Fatalf("the next holder ran %d forms' writes, want only the one that found the rows recorded: its next pass reads the recorded forms", got)
		}
	})
	t.Run("publication commits while the forms write waits", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		ids := eventMessageIDs(written)
		pending, stopped, _, err := readBatch(t.Context(), scene.outbox.deps)
		if err != nil || stopped {
			t.Fatalf("read the batch: stopped=%t error=%v", stopped, err)
		}
		published, err := scene.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer published.Rollback(context.Background())
		var publisherPID uint32
		if err := published.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&publisherPID); err != nil {
			t.Fatal(err)
		}
		if _, err := published.Exec(t.Context(), `update events set published_at = now() where id = any($1::bigint[])`, ids); err != nil {
			t.Fatal(err)
		}
		recorder := backendMatching("update event_message_ids m set message_id_form")
		deps := scene.outbox.deps
		deps.Store = tracedStore(t, scene.database, backendPIDTrace{recorder})
		type pass struct {
			batch batchResult
			err   error
		}
		done := make(chan pass, 1)
		go func() {
			batch, err := publishBatch(context.Background(), deps, unfenced{}, scene.outbox.instance, pending, false)
			done <- pass{batch, err}
		}()
		waitFor(t, "the forms write waiting for publication", func() bool {
			select {
			case got := <-done:
				t.Fatalf("the pass ended %+v before waiting for publication", got)
			default:
			}
			return backendWaitsOn(t, scene.database, recorder.pid.Load(), publisherPID)
		})
		if err := published.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, "the pass after publication committed", done); got.err != nil || !got.batch.blocked || got.batch.sent != 0 || got.batch.fenced {
			t.Fatalf("the pass answered %+v, want it blocked with nothing sent", got)
		}
		assertMessageIDForms(t, scene.database, ids, idFormUnset)
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the pass sent %d messages after publication committed", len(messages))
		}
	})
	t.Run("the forms transaction is refused", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		if _, err := scene.database.Pool.Exec(t.Context(), `
			alter table event_message_ids add constraint refuse_recorded_form check (message_id_form is null)
		`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := scene.database.Pool.Exec(context.Background(), `alter table event_message_ids drop constraint refuse_recorded_form`); err != nil {
				t.Errorf("remove the refused-form constraint: %v", err)
			}
		})
		pending, stopped, _, err := readBatch(t.Context(), scene.outbox.deps)
		if err != nil || stopped {
			t.Fatalf("read the batch: stopped=%t error=%v", stopped, err)
		}
		got, err := publishBatch(t.Context(), scene.outbox.deps, unfenced{}, scene.outbox.instance, pending, false)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "23514" || refused.ConstraintName != "refuse_recorded_form" || got.sent != 0 {
			t.Fatalf("the refused forms transaction answered %+v (%v), want its check violation with nothing sent", got, err)
		}
		assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormUnset)
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the refused forms transaction sent %d messages", len(messages))
		}
	})
}

// messageIDTraces records every statement its pool's connections run (statementTracer) and the
// backend of each one the backends match (backendPIDTrace).
type messageIDTraces struct {
	statements *statementTracer
	backends   backendPIDTrace
}

func (m messageIDTraces) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	m.backends.record(conn, data.SQL)
	return m.statements.TraceQueryStart(ctx, conn, data)
}

func (messageIDTraces) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
