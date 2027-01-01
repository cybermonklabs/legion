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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func (unfenced) TakeID() uuid.UUID { return uuid.Nil }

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

type laneMark struct{ calls, singles int }

// mark is how many batches and single publishes the outbox has made so far.
func (s *laneScene) mark() laneMark {
	calls, singles := s.publisher.snapshot()
	return laneMark{calls: len(calls), singles: len(singles)}
}

func (s *laneScene) requireSentAlone(t *testing.T, since laneMark, written []model.Event) {
	t.Helper()
	calls, singles := s.publisher.snapshot()
	alone := map[[2]string]int{}
	for _, single := range singles[since.singles:] {
		alone[[2]string{single.SourceEventID, single.Topic}]++
	}
	for _, event := range written {
		id := fmt.Sprint(event.ID)
		for _, call := range calls[since.calls:] {
			for _, item := range call.items {
				if item.SourceEventID == id {
					t.Fatalf("event %s, which may have been sent before, went in a fast batch on %s", id, item.Topic)
				}
			}
		}
		for _, subject := range laneSubjects() {
			if sends := alone[[2]string{id, subject}]; sends != 1 {
				t.Fatalf("event %s was sent alone %d times on %s, want once", id, sends, subject)
			}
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

func TestAPausedHolderReadsNothingOnceItsHoldIsAnothers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window int
	}{
		{"a holder that sends fast batches", 200},
		{"a holder that sends one publish at a time", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			lapseHold(t, scene.database, scene.outbox.instance)
			paused := New(scene.outbox.deps)
			paused.deps.LaneWindow = row.window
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
			scene.requireUnmarked(t, written)
			if end := paused.scan(t.Context(), pausedHold); !end.fenced {
				t.Fatalf("the paused holder's scan ended %+v, want it fenced by its read", end)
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
		})
	}
}

func TestAnEventWhoseRecordFailedGoesAloneAtTheNextScan(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	allow := scene.refuseMarks(t)
	written := scene.append(t, 20, 0, 0, 0)
	run := scene.scan(t)
	testwait.Receive(t, "the pass whose record fails to return", run.done)
	if !run.end.failed {
		t.Fatalf("the pass whose record was refused ended %+v, want it failed", run.end)
	}
	scene.requireCovered(t, 40)
	scene.requireUnmarked(t, written)
	allow()
	before := scene.mark()
	scene.scan(t).await(t)
	scene.requireSentAlone(t, before, written)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestAnEventWhoseSinglePublishWentUnansweredGoesAlone(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
	held := scene.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 1)
	defer held.Drop()
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the read of the events before the take ended %q", end)
	}
	first := scene.append(t, 1, 0, 0, 0)
	if scene.outbox.deps.prior.mayInclude(first[0].ID) {
		t.Fatalf("setup: event %d is not above the highest id read at the take", first[0].ID)
	}
	run := scene.scan(t)
	testwait.Receive(t, "the single publish stored with its answer withheld", held.Held())
	expireAcknowledgement(t, acknowledgements, "the single publish's acknowledgement wait")
	run.await(t)
	if row := readRefusedRow(t, scene.database, first[0].ID); row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("the unanswered event has %+v, want it backed off once", row)
	}
	held.Drop()
	fresh := scene.append(t, 4, 1, 0, 0)
	scene.makeDue(t)
	before := scene.mark()
	scene.scan(t).await(t)
	scene.requireSentAlone(t, before, first)
	scene.requireOneCoveredBatch(t, 0, fresh)
	scene.assertStored(t, append(first, fresh...), "")
}

func TestASendToAnyDestinationCountsItsEventAsSent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		state         sendState
		unjudged      error
		want          bool
	}{
		{"a wake that has no answer", laneWakeSubject(), lost, nil, true},
		{"a session's copy that has no answer", laneReaderSubject(), lost, nil, true},
		{"a wake that arrived", laneWakeSubject(), reached, nil, true},
		{"a wake that never went", laneWakeSubject(), unsent, nil, false},
		{"a role's forward that its holder's state held back", contracts.RoleTopicPrefix + "reviewer", failed, nil, false},
		{"a copy that nobody could judge", laneReaderSubject(), failed, errors.New("no answer"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prior := &priorSends{}
			prior.startTurn(0)
			event := &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: 1}}}
			event.sends = []*chainSend{
				{event: event, dest: destination{subject: laneSubjects()[0]}, state: unsent},
				{event: event, dest: destination{subject: row.subject, unjudged: row.unjudged}, state: row.state, err: row.unjudged},
			}
			if strings.HasPrefix(row.subject, contracts.RoleTopicPrefix) {
				event.sends[1].dest.forward = &roleForward{err: errors.New("the holder does not answer")}
			}
			prior.note([]*batchEvent{event})
			if got := prior.mayInclude(1); got != row.want {
				t.Fatalf("an event whose topic never went, with %s, counts as sent before: %t, want %t", row.name, got, row.want)
			}
		})
	}
}

func TestEventsHeldBehindAFailedSendGoAsOneBatchAtTheNextPass(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
	first := scene.append(t, 1, 0, 0, 0)
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the read of the events before the take ended %q", end)
	}
	waiting := scene.append(t, 20, 1, 0, 0)
	lost := scene.proxy.Withhold(laneSubjects()[0], "lane-event-001-only")
	defer lost.Drop()
	run := scene.scan(t)
	testwait.Receive(t, "the first event's single publish lost on the way", lost.Held())
	expireAcknowledgement(t, acknowledgements, "the lost publish's acknowledgement wait")
	run.await(t)
	if calls, singles := scene.publisher.snapshot(); len(calls) != 0 || len(singles) != 1 {
		t.Fatalf("the pass whose first send was lost made %d batches and %d single publishes, want that one publish alone", len(calls), len(singles))
	}
	lost.Drop()
	scene.makeDue(t)
	before := scene.mark()
	scene.scan(t).await(t)
	scene.requireSentAlone(t, before, first)
	scene.requireOneCoveredBatch(t, 0, waiting)
	scene.assertStored(t, append(first, waiting...), "")
}

type fencedAt struct{ deadline time.Time }

func (f fencedAt) Deadline() time.Time { return f.deadline }

func (fencedAt) TakeID() uuid.UUID { return uuid.Nil }

func TestEventsBehindABatchsLostFirstMessageGoAsOneBatchAtTheNextPass(t *testing.T) {
	t.Parallel()
	start := time.Now()
	deadline := start.Add(time.Minute)
	for _, row := range []struct {
		name string
		end  func(t *testing.T, proxy *testnats.Proxy, stop context.CancelFunc, acknowledgements, holds *clocktest.Fake)
		want scanEnd
	}{
		{"no answer within its wait", func(t *testing.T, _ *testnats.Proxy, _ context.CancelFunc, acknowledgements, _ *clocktest.Fake) {
			expireAcknowledgement(t, acknowledgements, "the first message's acknowledgement wait")
		}, scanEnd{}},
		{"the pass's stop", func(_ *testing.T, _ *testnats.Proxy, stop context.CancelFunc, _, _ *clocktest.Fake) { stop() }, scanEnd{}},
		{"the connection's loss", func(_ *testing.T, proxy *testnats.Proxy, _ context.CancelFunc, _, _ *clocktest.Fake) { proxy.Cut() }, scanEnd{natsLost: true}},
		{"the hold's deadline", func(t *testing.T, _ *testnats.Proxy, _ context.CancelFunc, _, holds *clocktest.Fake) {
			holds.AwaitArmedAt(t, "the batch's wait for the hold's deadline", deadline)
			holds.Set(deadline)
		}, scanEnd{fenced: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acknowledgements, holds := clocktest.New(start), clocktest.New(start)
			scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements), envoybustest.WithWindowClock(holds))
			scene.outbox.holdClock = holds
			scene.scan(t).await(t)
			written := scene.append(t, 20, 0, 0, 0)
			lost := scene.proxy.Withhold(laneSubjects()[0], "lane-event-001-only")
			defer lost.Drop()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			run := scene.scanUnder(ctx, fencedAt{deadline})
			testwait.Receive(t, "the batch's first message lost on the way", lost.Held())
			row.end(t, scene.proxy, stop, acknowledgements, holds)
			testwait.Receive(t, "the pass whose batch had no first answer to return", run.done)
			if run.end != row.want {
				t.Fatalf("the pass whose batch %s ended = %+v, want %+v", row.name, run.end, row.want)
			}
			calls, singles := scene.publisher.snapshot()
			if len(calls) != 1 || len(calls[0].items) != 40 || calls[0].outcome.Sent != 1 || calls[0].outcome.Stored != 0 || len(singles) != 0 {
				t.Fatalf("setup: the pass made batches %+v and %d single publishes, want one batch of 40 that handed NATS its first message alone", calls, len(singles))
			}
			if row.want.fenced {
				scene.requireUnmarked(t, written)
			}
			lost.Drop()
			scene.proxy.Restore()
			waitFor(t, "the client's connection", scene.client.Connected)
			scene.makeDue(t)
			before := scene.mark()
			scene.scan(t).await(t)
			scene.requireSentAlone(t, before, written[:1])
			scene.requireOneCoveredBatch(t, 1, written[1:])
			scene.assertStored(t, written, "")
		})
	}
}

func TestAReadThatOutlastsTheHoldsOldExpiryStillReadsTheLane(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	stall, err := scene.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stall.Rollback(context.Background())
	var stalling uint32
	if err := stall.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&stalling); err != nil {
		t.Fatal(err)
	}
	scene.scan(t).await(t)
	written := scene.append(t, 20, 0, 0, 0)
	answer := scene.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 40)
	defer answer.Drop()
	if _, err := stall.Exec(t.Context(), `lock table events in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	run := scene.scan(t)
	waitFor(t, "the read of waiting events stalled", func() bool {
		var waiting bool
		if err := scene.database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, stalling).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	expire := func(after string) {
		t.Helper()
		if _, err := scene.database.Pool.Exec(t.Context(), `
			update duty_holds set expires_at = clock_timestamp() + $2::interval where name = $1
		`, publisherHold, after); err != nil {
			t.Fatal(err)
		}
	}
	expire("0")
	if err := stall.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-answer.Held():
	case <-run.done:
		t.Fatalf("the stalled read left the lane unread, and its scan ended %+v", run.end)
	}
	pings := scene.proxy.Withhold("", "")
	defer pings.Release()
	expire("1 hour")
	answer.Release()
	pings.Release()
	run.await(t)
	scene.requireCovered(t, 40)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
}

func (s *laneScene) refuseMarks(t *testing.T) (allow func()) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `
		create function refuse_mark() returns trigger language plpgsql as $$
		begin
			if new.published_at is not null then raise exception 'the record fails'; end if;
			return new;
		end $$;
		create trigger refuse_mark before update on events for each row execute function refuse_mark();
	`); err != nil {
		t.Fatalf("make the records fail: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := s.database.Pool.Exec(t.Context(), `drop trigger refuse_mark on events`); err != nil {
			t.Fatalf("let the records succeed: %v", err)
		}
	}
}

func (s *laneScene) successorOffTheProxy(t *testing.T) (*laneScene, *duty.Hold) {
	t.Helper()
	client, err := envoybustest.Connect([]string{s.url})
	if err != nil {
		t.Fatalf("connect the successor's publisher: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	next := *s
	next.publisher = &laneRecordingPublisher{Publisher: client}
	deps := s.outbox.deps
	deps.Publisher = next.publisher
	next.outbox = New(deps)
	hold := takeHold(t, next.outbox)
	if end := next.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the successor's read of the events before its take ended %q", end)
	}
	return &next, hold
}

func TestABatchAnsweredAfterATakeOverMarksNothing(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(clocktest.New(time.Now())))
	allow := scene.refuseMarks(t)
	held := scene.proxy.WithholdFrom(laneSubjects()[1], "lane-event-005-only")
	defer held.Drop()
	scene.outbox.holdClock = clocktest.New(time.Now().Add(time.Hour))
	stopped := takeHold(t, scene.outbox)
	written := scene.append(t, 5, 0, 0, 0)
	late := &laneScan{done: make(chan struct{})}
	go func() {
		late.end = scene.outbox.scan(t.Context(), stopped)
		close(late.done)
	}()
	testwait.Receive(t, "the commit of the first holder's batch held at the proxy", held.Held())
	lapseHold(t, scene.database, scene.outbox.instance)
	next, hold := scene.successorOffTheProxy(t)
	before := next.mark()
	if end := next.outbox.scan(t.Context(), hold); !end.failed {
		t.Fatalf("the successor's scan whose record was refused ended %+v, want it failed", end)
	}
	next.requireSentAlone(t, before, written)
	scene.assertStored(t, written, "")
	next.requireUnmarked(t, written)
	allow()
	select {
	case <-stopped.Lost():
		t.Fatal("setup: the first holder knows that it lost the hold")
	case <-late.done:
		t.Fatalf("setup: the first holder's scan ended %+v before its batch was answered", late.end)
	default:
	}
	if scene.outbox.pastDeadline(stopped) {
		t.Fatal("setup: the first holder's own clock says that its hold has passed")
	}
	held.Release()
	testwait.Receive(t, "the first holder's scan to return", late.done)
	scene.requireCovered(t, 10)
	if !late.end.fenced {
		t.Fatalf("the first holder's scan ended %+v, want it fenced by its record", late.end)
	}
	scene.requireUnmarked(t, written)
	again := next.mark()
	if end := next.outbox.scan(t.Context(), hold); end != (scanEnd{}) {
		t.Fatalf("the successor's next scan ended %+v", end)
	}
	next.requireSentAlone(t, again, written)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestABatchRecordedAfterItsProcessTookTheHoldAgainMarksNothing(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	held := scene.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 40)
	defer held.Drop()
	first := takeHold(t, scene.outbox)
	written := scene.append(t, 20, 0, 0, 0)
	ended := make(chan scanEnd, 1)
	go func() { ended <- scene.outbox.scan(t.Context(), first) }()
	testwait.Receive(t, "the batch of the first take stored with its commit's answer withheld", held.Held())
	pings := scene.proxy.Withhold("", "")
	defer pings.Release()
	again := takeHold(t, scene.outbox)
	if first.TakeID() == again.TakeID() {
		t.Fatal("setup: the process's two takes share one id")
	}
	held.Release()
	pings.Release()
	if end := testwait.Receive(t, "the first take's scan", ended); !end.fenced {
		t.Fatalf("the first take's scan ended %+v, want it fenced by its record", end)
	}
	scene.requireCovered(t, 40)
	scene.requireUnmarked(t, written)
	scene.requireCounted(t, 40, 0)
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the second take's read of the events before it ended %q", end)
	}
	before := scene.mark()
	if end := scene.outbox.scan(t.Context(), again); end != (scanEnd{}) {
		t.Fatalf("the second take's scan ended %+v", end)
	}
	scene.requireSentAlone(t, before, written)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	scene.requireCounted(t, 80, 20)
}

func TestARecordMarksNoEventAfterItsReadOfTheHold(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	hold := takeHold(t, scene.outbox)
	event := scene.append(t, 1, 0, 0, 0)[0]
	var ended time.Time
	deps := scene.outbox.deps
	deps.take = hold.TakeID()
	deps.Store = tracedStore(t, scene.database, &afterFirstQuery{fragment: "from duty_holds", then: func() {
		lapseHold(t, scene.database, scene.outbox.instance)
		if err := scene.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&ended); err != nil {
			t.Fatalf("read when the hold ended: %v", err)
		}
	}})
	held, _, err := recordBatch(t.Context(), deps, []outcome{{id: event.ID, state: published, reached: laneSubjects(), batched: laneSubjects()}}, scene.outbox.instance, graphWrite{})
	if err != nil || ended.IsZero() {
		t.Fatalf("the record answered %v, and the hold ended behind its read at %v; want no error and a hold that ended", err, ended)
	}
	marked := publishedAt(t, scene.database, event.ID)
	if held != (marked != nil) {
		t.Errorf("the record answered that it held the hold: %t, and the event was marked at %v; want it marked only under the hold", held, marked)
	}
	if marked != nil && !marked.Before(ended) {
		t.Errorf("the event was marked at %s, after the hold had ended at %s", marked, ended)
	}
}

func TestATakeByAnotherProcessThatLeavesTheTakesIDEndsTheTurn(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	hold := takeHold(t, scene.outbox)
	written := scene.append(t, 20, 0, 0, 0)
	tag, err := scene.database.Pool.Exec(t.Context(), `
		update duty_holds set holder = $2, expires_at = now() + interval '1 hour' where name = $1 and token_write = $3
	`, publisherHold, uuid.New(), hold.TakeID())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take the hold as a build that writes no take id: %d rows, %v", tag.RowsAffected(), err)
	}
	if end := scene.outbox.scan(t.Context(), hold); !end.fenced {
		t.Fatalf("the scan ended %+v, want it fenced by its read", end)
	}
	if calls, singles := scene.publisher.snapshot(); len(calls) != 0 || len(singles) != 0 {
		t.Fatalf("the scan sent %d batches and %d single publishes beside the hold's new process", len(calls), len(singles))
	}
	scene.requireUnmarked(t, written)
}

func TestAnEarlierTakeThatLandsLateEndsTheTurn(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	earlier := takeHold(t, scene.outbox)
	hold := takeHold(t, scene.outbox)
	written := scene.append(t, 20, 0, 0, 0)
	tag, err := scene.database.Pool.Exec(t.Context(), `
		update duty_holds set token_write = $3 where name = $1 and holder = $2
	`, publisherHold, scene.outbox.instance, earlier.TakeID())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("land the earlier take over the later one: %d rows, %v", tag.RowsAffected(), err)
	}
	var holder uuid.UUID
	if err := scene.database.Pool.QueryRow(t.Context(), `
		select holder from duty_holds where name = $1 and expires_at > clock_timestamp()
	`, publisherHold).Scan(&holder); err != nil || holder != scene.outbox.instance {
		t.Fatalf("setup: the hold's row names %s live (%v), want the process %s itself", holder, err, scene.outbox.instance)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan holdEnd, 1)
	go func() { ended <- scene.outbox.publish(ctx, hold) }()
	testwait.Until(t, "the turn ending, or a send of it", func() (int, bool) {
		calls, singles := scene.publisher.snapshot()
		return len(calls) + len(singles), len(ended) == 1 || len(calls)+len(singles) > 0
	})
	cancel()
	if end := testwait.Receive(t, "the turn to end", ended); end != holdLost {
		t.Fatalf("the turn whose take was written over ended %q, want %q", end, holdLost)
	}
	if calls, singles := scene.publisher.snapshot(); len(calls) != 0 || len(singles) != 0 {
		t.Fatalf("the turn sent %d batches and %d single publishes, want none", len(calls), len(singles))
	}
	scene.requireUnmarked(t, written)
	stop := runOn(t, New(scene.outbox.deps))
	defer stop()
	scene.waitForMarks(t, written)
	scene.requireSentAlone(t, laneMark{}, written)
	scene.assertStored(t, written, "")
}

type failingRead struct {
	fragment string
	once     sync.Once
	failed   chan struct{}
	bounded  bool
}

func (f *failingRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, f.fragment) {
		f.once.Do(func() {
			_, f.bounded = ctx.Deadline()
			ended, end := context.WithCancelCause(ctx)
			end(errors.New("the test fails this read"))
			ctx = ended
			close(f.failed)
		})
	}
	return ctx
}

func (*failingRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type afterFirstQuery struct {
	fragment string
	then     func()
	once     sync.Once
}

type followedQuery struct{}

func (f *afterFirstQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, followedQuery{}, strings.Contains(data.SQL, f.fragment))
}

func (f *afterFirstQuery) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if followed, _ := ctx.Value(followedQuery{}).(bool); followed {
		f.once.Do(f.then)
	}
}
