package outbox

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type stateOnlyLane struct {
	*laneScene
	original map[int64][3]string
}

func newStateOnlyLane(t *testing.T, options ...envoybustest.ConnectOption) *stateOnlyLane {
	t.Helper()
	scene := newLaneScene(t, options...)
	activateStateOnly(t, scene.database)
	return &stateOnlyLane{laneScene: scene, original: map[int64][3]string{}}
}

func (s *stateOnlyLane) append(t *testing.T, count, offset, oversized, routed int) []model.Event {
	t.Helper()
	written := s.laneScene.append(t, count, offset, oversized, routed)
	for id, value := range deliveryWriteEvents(t, s.database, written) {
		s.original[id] = value
	}
	return written
}

func (s *stateOnlyLane) assertEvents(t *testing.T) {
	t.Helper()
	var written []model.Event
	for id := range s.original {
		written = append(written, model.Event{ID: id})
	}
	deliveryWriteAssertEvents(t, s.database, "state-only", s.original, written)
}

func stateOnlyRefusedRow(t *testing.T, database *store.Store, id int64) refusedRow {
	t.Helper()
	var row refusedRow
	if err := database.Pool.QueryRow(t.Context(), `select published_destinations, refused_destinations, attempt_count,
		next_attempt_at, published_at, publish_error from event_delivery_state where id = $1`, id).Scan(
		&row.destinations, &row.refused, &row.attempts, &row.nextAttempt, &row.publishedAt, &row.failure); err != nil {
		t.Fatalf("read authoritative event %d: %v", id, err)
	}
	return row
}

func stateOnlyPublishedAt(t *testing.T, database *store.Store, id int64) *time.Time {
	t.Helper()
	return stateOnlyRefusedRow(t, database, id).publishedAt
}

func (s *stateOnlyLane) requireUnmarked(t *testing.T, written []model.Event) {
	t.Helper()
	s.assertEvents(t)
	for _, event := range written {
		row := stateOnlyRefusedRow(t, s.database, event.ID)
		if row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil || len(row.destinations) != 0 || len(row.refused) != 0 {
			t.Fatalf("authoritative event %d progressed despite a failed or fenced record: %+v", event.ID, row)
		}
	}
}

func (s *stateOnlyLane) assertPublishedWithoutAttempts(t *testing.T, written []model.Event) {
	t.Helper()
	s.assertEvents(t)
	for _, event := range written {
		row := stateOnlyRefusedRow(t, s.database, event.ID)
		if row.publishedAt == nil || row.attempts != 0 || row.nextAttempt != nil {
			t.Fatalf("authoritative event %d: %+v, want published without attempts", event.ID, row)
		}
	}
}

func (s *stateOnlyLane) makeDue(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `update event_delivery_state set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatal(err)
	}
}

func (s *stateOnlyLane) refuseMarks(t *testing.T) func() {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `
		create function refuse_mark() returns trigger language plpgsql as $$
		begin
			if new.published_at is not null then raise exception 'the record fails'; end if;
			return new;
		end $$;
		create trigger refuse_mark before update on event_delivery_state for each row execute function refuse_mark();
	`); err != nil {
		t.Fatalf("refuse authoritative marks: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := s.database.Pool.Exec(t.Context(), `drop trigger refuse_mark on event_delivery_state`); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *stateOnlyLane) successorOffTheProxy(t *testing.T) (*stateOnlyLane, *duty.Hold) {
	t.Helper()
	next, hold := s.laneScene.successorOffTheProxy(t)
	return &stateOnlyLane{laneScene: next, original: s.original}, hold
}

func TestStateOnlyAnEventWhoseRecordFailedGoesAloneAtTheNextScan(t *testing.T) {
	t.Parallel()
	scene := newStateOnlyLane(t)
	allow := scene.refuseMarks(t)
	written := scene.append(t, 20, 0, 0, 0)
	run := scene.scan(t)
	testwait.Receive(t, "the pass whose authoritative record fails", run.done)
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

func TestStateOnlyAnEventWhoseSinglePublishWentUnansweredGoesAlone(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newStateOnlyLane(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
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
	if row := stateOnlyRefusedRow(t, scene.database, first[0].ID); row.publishedAt != nil || row.attempts != 1 {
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
	scene.assertEvents(t)
}

func TestStateOnlyABatchAnsweredAfterATakeOverMarksNothing(t *testing.T) {
	t.Parallel()
	scene := newStateOnlyLane(t)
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
		t.Fatalf("the successor made %d batches and %d single publishes, want each event alone on each subject twice", len(calls), len(singles))
	}
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestStateOnlyABatchRecordedAfterItsProcessTookTheHoldAgainMarksNothing(t *testing.T) {
	t.Parallel()
	scene := newStateOnlyLane(t)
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

func TestStateOnlyABatchWhoseRecordWriteFailsIsLeftAsItWasRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	activateStateOnly(t, database)
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "TT.victim"})
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "reply", IssueKey: new("T-1"), Body: "Reviewed", ReplyTo: &root,
		}},
	})
	original := deliveryWriteEvents(t, database, []model.Event{event})
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_destination() returns trigger language plpgsql as $$
		begin raise exception 'recording destinations is failing'; end $$;
		create trigger refuse_destination before update of published_destinations on event_delivery_state
		for each row execute function refuse_destination();
	`); err != nil {
		t.Fatalf("make the authoritative record write fail: %v", err)
	}
	publisher := &countingPublisher{}
	var logs lockedBuffer
	registry, published := publishedCounter()
	outbox := New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, EventsPublished: published,
		Listen: database.Pool.Listener, Logger: slog.New(slog.NewTextHandler(&logs, nil))}))
	stop, atRest := runResting(t, outbox, clocktest.New(time.Time{}))
	defer stop()
	waitFor(t, "the event's four destinations sent", func() bool { return len(publisher.attempted()) >= 4 })
	atRest("the holder to rest after the failing authoritative record write")
	const warning = `msg="dispatch outbox: invalid direct session destination"`
	if strings.Contains(logs.String(), warning) {
		t.Error("logged a direct session refusal before the failed record was stored")
	}
	if count := publishedTotal(t, registry); count != 0 {
		t.Fatalf("the failed record counted %v events published, want 0", count)
	}
	row := stateOnlyRefusedRow(t, database, event.ID)
	if len(row.refused) != 0 || len(row.destinations) != 0 || row.attempts != 0 || row.publishedAt != nil || row.nextAttempt != nil {
		t.Fatalf("the failed record left authoritative progress: %+v", row)
	}
	deliveryWriteAssertEvents(t, database, "state-only", original, []model.Event{event})
	if _, err := database.Pool.Exec(t.Context(), `drop trigger refuse_destination on event_delivery_state`); err != nil {
		t.Fatal(err)
	}
	broker.Publish(model.Event{})
	waitFor(t, "the event published once authoritative state records again", func() bool {
		return stateOnlyPublishedAt(t, database, event.ID) != nil
	})
	row = stateOnlyRefusedRow(t, database, event.ID)
	if len(row.destinations) != 4 || row.attempts != 0 {
		t.Fatalf("after retry: authoritative state %+v, want four destinations and no attempt", row)
	}
	stop()
	row = stateOnlyRefusedRow(t, database, event.ID)
	if row.refused["notifications.agent.TT.victim"] == "" || strings.Count(logs.String(), warning) != 1 {
		t.Fatalf("after retry: refusals=%v warnings=%d, want one stored refusal and warning", row.refused, strings.Count(logs.String(), warning))
	}
	if count := publishedTotal(t, registry); count != 1 {
		t.Fatalf("the successful retry counted %v events published, want 1", count)
	}
	deliveryWriteAssertEvents(t, database, "state-only", original, []model.Event{event})
}

func TestStateOnlyABatchThatFoundNATSLostEndsTheTurnAsNATSLostWhenItsRecordFails(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	activateStateOnly(t, database)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "sent on a silent connection"}},
	})
	original := deliveryWriteEvents(t, database, []model.Event{event})
	publisher := &silentConnection{}
	tracer := &recordPastItsTimeout{}
	outbox := holding(t, Deps{Store: tracedStore(t, database, tracer), Publisher: publisher})
	var end scanEnd
	testwait.Returns(t, "the scan returning", func() { end = outbox.scan(ctx, unfenced{}) })
	if probes := publisher.probes.Load(); probes != 1 {
		t.Fatalf("the batch probed its connection %d times, want once", probes)
	}
	if records := len(tracer.matching(batchRecord)); records != 1 {
		t.Fatalf("the batch's record ran %d times, want once", records)
	}
	var recorded bool
	if err := database.Pool.QueryRow(ctx, `select owed_seq is not null from event_delivery_state where id = $1`, event.ID).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded {
		t.Fatalf("event %d has an authoritative owed snapshot despite the failed record", event.ID)
	}
	row := stateOnlyRefusedRow(t, database, event.ID)
	if row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil || len(row.destinations) != 0 || len(row.refused) != 0 {
		t.Fatalf("the failed record left authoritative progress: %+v", row)
	}
	if want := (scanEnd{natsLost: true, failed: true}); end != want {
		t.Fatalf("the scan ended %+v, want %+v", end, want)
	}
	deliveryWriteAssertEvents(t, database, "state-only", original, []model.Event{event})
}

func TestStateOnlyAnOutboxThatDiesBetweenAckAndMarkPublishesAgainWithoutDuplicates(t *testing.T) {
	t.Parallel()
	const issues, count = 2, 10
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	database := storetest.Open(t)
	broker := events.NewBroker()
	seeded := seedThroughputBacklog(t, database, broker, issues, count)
	activateStateOnly(t, database)
	original := deliveryWriteEvents(t, database, seeded)
	const wantOnDestinations, wantKept = 2*count + count/2, count
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_mark() returns trigger language plpgsql as $$
		begin
			if new.published_at is not null then raise exception 'the process died before the mark'; end if;
			return new;
		end $$;
		create trigger refuse_mark before update on event_delivery_state for each row execute function refuse_mark();
	`); err != nil {
		t.Fatal(err)
	}
	unpublished := func() int {
		t.Helper()
		var left int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_state where published_at is null`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left
	}
	dyingRegistry, dyingCount := publishedCounter()
	dying := wiredOutbox(t, database, client, client, broker)
	dying.deps.EventsPublished = dyingCount
	stop := runOn(t, dying)
	reader := testnats.Connect(t, url)
	defer reader.Close()
	waitFor(t, "every destination and the kept lane acknowledged", func() bool {
		_, all := streamOrder(t, reader)
		return len(all) == wantOnDestinations+wantKept
	})
	stop()
	if left := unpublished(); left != count {
		t.Fatalf("%d events were marked despite every authoritative mark failing", count-left)
	}
	deliveryWriteAssertEvents(t, database, "state-only", original, seeded)
	dead := uuid.New()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + make_interval(secs => $3))
		on conflict (name) do update set holder = excluded.holder, expires_at = excluded.expires_at
	`, publisherHold, dead, stagedAhead.Seconds()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `drop trigger refuse_mark on event_delivery_state`); err != nil {
		t.Fatal(err)
	}
	timers := clocktest.New(time.Time{})
	standby := wiredOutbox(t, database, client, client, broker)
	standbyRegistry, standbyCount := publishedCounter()
	standby.deps.EventsPublished = standbyCount
	standby.clock = timers
	waits := standbyWaits(t, standby)
	stop = runOn(t, standby)
	defer stop()
	lapseTimer := testwait.Until(t, "the standby's timer for the still-live dead holder", func() (time.Time, bool) {
		if standby.Publishing() {
			t.Fatal("the next holder took the publisher hold while the dead holder was live")
		}
		if waits() == 0 {
			return time.Time{}, false
		}
		armed := timers.Armed()
		if len(armed) == 0 || !armed[0].After(timers.Now().Add(publisherHoldOptions.TTL)) {
			return time.Time{}, false
		}
		return armed[0], true
	})
	if left := unpublished(); left != count || standby.Publishing() {
		t.Fatalf("before lapse: unpublished=%d publishing=%t, want %d and false", left, standby.Publishing(), count)
	}
	var lapsedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `update duty_holds set expires_at = now()
		where name = $1 and holder = $2 returning expires_at`, publisherHold, dead).Scan(&lapsedAt); err != nil {
		t.Fatal(err)
	}
	timers.Set(lapseTimer)
	waitFor(t, "the next holder's marks and count", func() bool {
		return unpublished() == 0 && publishedTotal(t, standbyRegistry) >= count
	})
	var firstPublished time.Time
	if err := database.Pool.QueryRow(t.Context(), `select min(published_at) from event_delivery_state`).Scan(&firstPublished); err != nil {
		t.Fatal(err)
	}
	if firstPublished.Before(lapsedAt) {
		t.Fatalf("publication %s preceded the dead holder's lapse %s", firstPublished, lapsedAt)
	}
	if old, next := publishedTotal(t, dyingRegistry), publishedTotal(t, standbyRegistry); old != 0 || next != count {
		t.Fatalf("dying=%v next=%v published, want 0 and %d", old, next, count)
	}
	assertStreamInOrderPerDestination(t, url, wantOnDestinations)
	assertKeptLaneInOrder(t, url, "reviewer", seeded, wantKept)
	deliveryWriteAssertEvents(t, database, "state-only", original, seeded)
}
