package outbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func lapseHold(t *testing.T, database *store.Store, holder uuid.UUID) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update duty_holds set expires_at = clock_timestamp() - interval '1 second' where name = $1 and holder = $2
	`, publisherHold, holder)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lapse the publisher hold of %s: %d rows, %v", holder, tag.RowsAffected(), err)
	}
}

func takeHold(t *testing.T, box *Outbox) *duty.Hold {
	t.Helper()
	hold, _ := box.tryHold(t.Context())
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	return hold
}

func (s *laneScene) publishAsAnEarlierHolder(t *testing.T, written []model.Event) {
	t.Helper()
	window := s.client.WindowUntil(nil)
	for _, event := range written {
		item, subjects, err := Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, subject := range subjects {
			item.Topic = subject
			if err := testwait.Receive(t, "the earlier holder's stored, unmarked send", window.PublishAsync(item)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func (s *laneScene) waitForMarks(t *testing.T, written []model.Event) {
	t.Helper()
	waitFor(t, "every event marked published", func() bool {
		for _, event := range written {
			if publishedAt(t, s.database, event.ID) == nil {
				return false
			}
		}
		return true
	})
}

func (s *laneScene) requireSentAlone(t *testing.T, since int, written []model.Event) {
	t.Helper()
	calls, singles := s.publisher.snapshot()
	alone := map[string]int{}
	for _, single := range singles {
		alone[single.SourceEventID]++
	}
	for _, event := range written {
		id := fmt.Sprint(event.ID)
		for _, call := range calls[since:] {
			for _, item := range call.items {
				if item.SourceEventID == id {
					t.Fatalf("event %s, which may have been sent before, went in a fast batch on %s", id, item.Topic)
				}
			}
		}
		if alone[id] < len(laneSubjects()) {
			t.Fatalf("event %s was sent alone %d times, want it on each of its %d subjects", id, alone[id], len(laneSubjects()))
		}
	}
}

func (s *laneScene) requireOneCoveredBatch(t *testing.T, since int, written []model.Event) {
	t.Helper()
	calls, _ := s.publisher.snapshot()
	calls = calls[since:]
	if len(calls) != 1 || len(calls[0].items) != 2*len(written) || calls[0].outcome.Err != nil || calls[0].outcome.Stored != len(calls[0].items) {
		t.Fatalf("batches %+v, want one covered batch of the %d events no process had sent", calls, len(written))
	}
	for index, item := range calls[0].items {
		if want := fmt.Sprint(written[index/2].ID); item.SourceEventID != want {
			t.Fatalf("batch item %d is of event %s, want %s", index, item.SourceEventID, want)
		}
	}
}

func (s *laneScene) stopWithItsBatchUnanswered(t *testing.T) []model.Event {
	t.Helper()
	held := s.proxy.WithholdPublishAck(bus.Stream, 40)
	defer held.Drop()
	written := s.append(t, 20, 0, 0, 0)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	run := s.scanUntil(ctx)
	testwait.Receive(t, "the lane's 40 sends stored with the commit's answer withheld", held.Held())
	stop()
	testwait.Receive(t, "the stopped holder's scan to return", run.done)
	s.assertStored(t, written, "")
	s.requireUnmarked(t, written[len(written)-1:])
	return written
}

func (s *laneScene) requireUnmarked(t *testing.T, written []model.Event) {
	t.Helper()
	for _, event := range written {
		row := readRefusedRow(t, s.database, event.ID)
		if row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil {
			t.Fatalf("event %d has published_at %v, attempt_count %d and next_attempt_at %v, want it unmarked with nothing scheduled",
				event.ID, row.publishedAt, row.attempts, row.nextAttempt)
		}
		if _, _, reached := eventState(t, s.database, event.ID); len(reached) != 0 {
			t.Fatalf("event %d records %v reached, want nothing", event.ID, reached)
		}
	}
}

func TestEveryEventCommittedBeforeATakeGoesAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		next func(t *testing.T, scene *laneScene) (*Outbox, []model.Event)
	}{
		{"a holder that died with its batch unmarked", func(t *testing.T, scene *laneScene) (*Outbox, []model.Event) {
			written := scene.stopWithItsBatchUnanswered(t)
			lapseHold(t, scene.database, scene.outbox.instance)
			return New(scene.outbox.deps), written
		}},
		{"a holder that released its hold", func(t *testing.T, scene *laneScene) (*Outbox, []model.Event) {
			written := scene.append(t, 20, 0, 0, 0)
			scene.publishAsAnEarlierHolder(t, written)
			if _, err := scene.database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
				t.Fatal(err)
			}
			return New(scene.outbox.deps), written
		}},
		{"the same process, whose row still names it", func(t *testing.T, scene *laneScene) (*Outbox, []model.Event) {
			written := scene.append(t, 20, 0, 0, 0)
			scene.publishAsAnEarlierHolder(t, written)
			return scene.outbox, written
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			next, written := row.next(t, scene)
			before, _ := scene.publisher.snapshot()
			atRest := restReading(t, next)
			stop := runOn(t, next)
			defer stop()
			scene.waitForMarks(t, written)
			scene.requireSentAlone(t, len(before), written)
			scene.assertStored(t, written, "")
			atRest("the next holder resting once the earlier holder's events are marked")
			fresh := scene.append(t, 5, 20, 0, 0)
			scene.waitForMarks(t, fresh)
			scene.requireOneCoveredBatch(t, len(before), fresh)
			scene.assertStored(t, append(written, fresh...), "")
		})
	}
}

func TestATakeThatWaitedCountsWhatItsHolderSentMeanwhile(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	ending, err := scene.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer ending.Rollback(context.Background())
	var holderPID uint32
	if err := ending.QueryRow(t.Context(), `
		update duty_holds set expires_at = now() - interval '1 second' where name = $1 returning pg_backend_pid()
	`, publisherHold).Scan(&holderPID); err != nil {
		t.Fatalf("lapse the earlier holder's row, uncommitted: %v", err)
	}
	next := New(scene.outbox.deps)
	taken := make(chan *duty.Hold, 1)
	go func() {
		hold, _ := next.tryHold(t.Context())
		taken <- hold
	}()
	waitFor(t, "the take waiting on the hold's row", func() bool {
		var waiting bool
		if err := scene.database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, holderPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	written := scene.append(t, 20, 0, 0, 0)
	scene.publishAsAnEarlierHolder(t, written)
	if err := ending.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	hold := testwait.Receive(t, "the take that waited", taken)
	if hold == nil {
		t.Fatal("the take that waited did not take the lapsed hold")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan holdEnd, 1)
	go func() { ended <- next.publish(ctx, hold) }()
	scene.waitForMarks(t, written)
	stop()
	testwait.Receive(t, "the turn to end", ended)
	scene.requireSentAlone(t, 0, written)
	scene.assertStored(t, written, "")
}

func TestAPausedHolderReadsNothingOnceItsHoldIsAnothers(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	lapseHold(t, scene.database, scene.outbox.instance)
	paused := New(scene.outbox.deps)
	paused.holdClock = clocktest.New(time.Now())
	pausedHold := takeHold(t, paused)
	lapseHold(t, scene.database, paused.instance)
	current := New(scene.outbox.deps)
	currentHold := takeHold(t, current)
	if end := current.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the successor's read of the events before its take ended %q", end)
	}
	written := scene.append(t, 20, 0, 0, 0)
	if paused.pastDeadline(pausedHold) {
		t.Fatal("setup: the paused holder's own clock says that its hold has passed")
	}
	if end := paused.scan(t.Context(), pausedHold); end != (scanEnd{}) {
		t.Fatalf("the paused holder's scan ended %+v", end)
	}
	if calls, singles := scene.publisher.snapshot(); len(calls) != 0 || len(singles) != 0 {
		t.Fatalf("the paused holder sent %d batches and %d single publishes beside its successor", len(calls), len(singles))
	}
	if end := current.scan(t.Context(), currentHold); end != (scanEnd{}) {
		t.Fatalf("the successor's scan ended %+v", end)
	}
	scene.requireOneCoveredBatch(t, 0, written)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestAnEventWhoseRecordFailedGoesAloneAtTheNextScan(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	if _, err := scene.database.Pool.Exec(t.Context(), `
		create function refuse_mark() returns trigger language plpgsql as $$
		begin
			if new.published_at is not null then raise exception 'the record fails'; end if;
			return new;
		end $$;
		create trigger refuse_mark before update on events for each row execute function refuse_mark();
	`); err != nil {
		t.Fatalf("make the record fail: %v", err)
	}
	written := scene.append(t, 20, 0, 0, 0)
	run := scene.scan(t)
	testwait.Receive(t, "the pass whose record fails to return", run.done)
	if !run.end.failed {
		t.Fatalf("the pass whose record was refused ended %+v, want it failed", run.end)
	}
	scene.requireCovered(t, 40)
	scene.requireUnmarked(t, written)
	if _, err := scene.database.Pool.Exec(t.Context(), `drop trigger refuse_mark on events`); err != nil {
		t.Fatal(err)
	}
	scene.scan(t).await(t)
	scene.requireSentAlone(t, 1, written)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestAnEventWhoseSinglePublishWentUnansweredGoesAlone(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
	held := scene.proxy.WithholdPublishAck(bus.Stream, 1)
	defer held.Drop()
	first := scene.append(t, 1, 0, 0, 0)
	run := scene.scan(t)
	testwait.Receive(t, "the single publish stored with its answer withheld", held.Held())
	run.await(t)
	if row := readRefusedRow(t, scene.database, first[0].ID); row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("the unanswered event has %+v, want it backed off once", row)
	}
	held.Drop()
	fresh := scene.append(t, 4, 1, 0, 0)
	scene.makeDue(t)
	scene.scan(t).await(t)
	scene.requireSentAlone(t, 0, first)
	scene.requireOneCoveredBatch(t, 0, fresh)
	scene.assertStored(t, append(first, fresh...), "")
}

func TestABatchAnsweredAfterATakeOverMarksNothing(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	stale := scene.outbox
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	defer held.Drop()
	written := scene.append(t, 20, 0, 0, 0)
	run := scene.scan(t)
	testwait.Receive(t, "the stale holder's batch stored with its commit's answer withheld", held.Held())
	lapseHold(t, scene.database, stale.instance)
	current := New(stale.deps)
	hold := takeHold(t, current)
	held.Release()
	testwait.Receive(t, "the stale holder's scan to return", run.done)
	if !run.end.fenced {
		t.Fatalf("the stale holder's scan ended %+v, want it fenced by its record", run.end)
	}
	scene.requireCovered(t, 40)
	scene.requireUnmarked(t, written)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan holdEnd, 1)
	go func() { ended <- current.publish(ctx, hold) }()
	scene.waitForMarks(t, written)
	stop()
	testwait.Receive(t, "the current holder's turn to end", ended)
	scene.requireSentAlone(t, 1, written)
	scene.assertStored(t, written, "")
}

type failingRead struct {
	fragment string
	once     sync.Once
	failed   chan struct{}
}

func (f *failingRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, f.fragment) {
		f.once.Do(func() {
			ended, end := context.WithCancelCause(ctx)
			end(errors.New("the test fails this read"))
			ctx = ended
			close(f.failed)
		})
	}
	return ctx
}

func (*failingRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestATakeThatCannotReadThePriorSendsSendsNothing(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	written := scene.append(t, 20, 0, 0, 0)
	scene.publishAsAnEarlierHolder(t, written[:10])
	lapseHold(t, scene.database, scene.outbox.instance)
	failing := &failingRead{fragment: "max(id)", failed: make(chan struct{})}
	deps := scene.outbox.deps
	deps.Store = tracedStore(t, deps.Store, failing)
	next := New(deps)
	fake := clocktest.New(time.Time{})
	next.clock = fake
	stop := runOn(t, next)
	defer stop()
	testwait.Receive(t, "the read after the take failing", failing.failed)
	retryAt := fake.Now().Add(holdRetry)
	fake.AwaitArmedAt(t, "the wait before the next take", retryAt)
	waitFor(t, "the turn's hold released", func() bool {
		var holds int
		if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from duty_holds where name = $1`, publisherHold).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return holds == 0
	})
	if calls, singles := scene.publisher.snapshot(); len(calls) != 0 || len(singles) != 0 || next.claims.Load() != 0 {
		t.Fatalf("the turn whose read failed sent %d batches and %d single publishes in %d scans, want none", len(calls), len(singles), next.claims.Load())
	}
	fake.Set(retryAt)
	scene.waitForMarks(t, written)
	scene.requireSentAlone(t, 0, written)
	scene.assertStored(t, written, "")
}
