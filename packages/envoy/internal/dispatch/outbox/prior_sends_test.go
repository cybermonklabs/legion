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
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/testnatsstream"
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

type laneMark struct{ calls, singles int }

// mark is how many batches and single publishes the outbox has made so far.
func (s *laneScene) mark() laneMark {
	calls, singles := s.publisher.snapshot()
	return laneMark{calls: len(calls), singles: len(singles)}
}

func (s *laneScene) requireSentAlone(t *testing.T, since laneMark, written []model.Event) {
	t.Helper()
	calls, singles := s.publisher.snapshot()
	alone := map[[2]string]bool{}
	for _, single := range singles[since.singles:] {
		alone[[2]string{single.SourceEventID, single.Topic}] = true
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
			if !alone[[2]string{id, subject}] {
				t.Fatalf("event %s was not sent again alone on %s", id, subject)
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

func (s *laneScene) stopWithItsBatchUnanswered(t *testing.T) []model.Event {
	t.Helper()
	held := s.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 40)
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
			before := scene.mark()
			atRest := restReading(t, next)
			stop := runOn(t, next)
			defer stop()
			scene.waitForMarks(t, written)
			scene.requireSentAlone(t, before, written)
			scene.assertStored(t, written, "")
			atRest("the next holder resting once the earlier holder's events are marked")
			fresh := scene.append(t, 5, 20, 0, 0)
			scene.waitForMarks(t, fresh)
			scene.requireOneCoveredBatch(t, before.calls, fresh)
			scene.assertStored(t, append(written, fresh...), "")
		})
	}
}

func TestEachTakeByOneProcessSendsAloneWhatAnotherSentBefore(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	lapseHold(t, scene.database, scene.outbox.instance)
	var written []model.Event
	for take := range 2 {
		other := New(scene.outbox.deps)
		otherHold := takeHold(t, other)
		lane := scene.append(t, 5, len(written), 0, 0)
		scene.publishAsAnEarlierHolder(t, lane[:1])
		if err := otherHold.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		scene.requireUnmarked(t, lane)
		before := scene.mark()
		hold := takeHold(t, scene.outbox)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		ended := make(chan holdEnd, 1)
		go func() { ended <- scene.outbox.publish(ctx, hold) }()
		scene.waitForMarks(t, lane)
		stop()
		if end := testwait.Receive(t, "the process giving the hold up", ended); end != stopping {
			t.Fatalf("take %d ended %q, want %q", take+1, end, stopping)
		}
		scene.requireSentAlone(t, before, lane)
		written = append(written, lane...)
		scene.assertStored(t, written, "")
	}
	scene.assertPublishedWithoutAttempts(t, written)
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
	scene.requireUnmarked(t, written)
	if err := ending.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	hold := testwait.Receive(t, "the take that waited", taken)
	if hold == nil {
		t.Fatal("the take that waited did not take the lapsed hold")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	before := scene.mark()
	ended := make(chan holdEnd, 1)
	go func() { ended <- next.publish(ctx, hold) }()
	scene.waitForMarks(t, written)
	stop()
	testwait.Receive(t, "the turn to end", ended)
	scene.requireSentAlone(t, before, written)
	scene.assertStored(t, written, "")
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
		want          bool
	}{
		{"a wake that has no answer", laneWakeSubject(), lost, true},
		{"a session's copy that has no answer", laneReaderSubject(), lost, true},
		{"a wake that arrived", laneWakeSubject(), reached, true},
		{"a wake that never went", laneWakeSubject(), unsent, false},
		{"a role's forward that its holder's state held back", contracts.RoleTopicPrefix + "reviewer", failed, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prior := &priorSends{}
			prior.startTurn(0)
			event := &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: 1}}}
			event.sends = []*chainSend{
				{event: event, dest: destination{subject: laneSubjects()[0]}, state: unsent},
				{event: event, dest: destination{subject: row.subject}, state: row.state},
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

func TestEventsBehindABatchsLostFirstMessageGoAsOneBatchAtTheNextPass(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(clocktest.New(time.Now())))
	scene.scan(t).await(t)
	written := scene.append(t, 20, 0, 0, 0)
	lost := scene.proxy.Withhold(laneSubjects()[0], "lane-event-001-only")
	defer lost.Drop()
	run := scene.scan(t)
	testwait.Receive(t, "the batch's first message lost on the way", lost.Held())
	run.await(t)
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 1 || len(calls[0].items) != 40 || calls[0].outcome.Sent != 1 || calls[0].outcome.Stored != 0 || len(singles) != 0 {
		t.Fatalf("setup: the pass made batches %+v and %d single publishes, want one batch of 40 that handed NATS its first message alone", calls, len(singles))
	}
	lost.Drop()
	scene.makeDue(t)
	before := scene.mark()
	scene.scan(t).await(t)
	scene.requireSentAlone(t, before, written[:1])
	scene.requireOneCoveredBatch(t, 1, written[1:])
	scene.assertStored(t, written, "")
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
	held := scene.proxy.Withhold(laneSubjects()[1], "lane-event-005-only")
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
	pings := scene.proxy.Withhold("", "")
	defer pings.Release()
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
	pings.Release()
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
	calls, singles := next.publisher.snapshot()
	if len(calls) != 0 || len(singles) != 2*len(laneSubjects())*len(written) {
		t.Fatalf("the successor made %d batches and %d single publishes, want each of the %d events alone on each subject twice", len(calls), len(singles), len(written))
	}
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
	if !failing.bounded {
		t.Fatal("the read after the take has no time limit, so a connection that never answers keeps the hold and sends nothing")
	}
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
	scene.requireSentAlone(t, laneMark{}, written)
	scene.assertStored(t, written, "")
}
