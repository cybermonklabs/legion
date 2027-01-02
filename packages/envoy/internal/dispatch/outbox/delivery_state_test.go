package outbox

import (
	"io/fs"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDeliveryStateLeavesCommittedEventsUnchanged(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	box := holding(t, Deps{Store: database})
	before := committedEvent(t, database, id)
	delay := time.Hour
	for _, result := range []outcome{
		{id: id, state: backedOff, reached: []string{"notifications.agent.first"}, attempts: 1, delay: &delay, failure: "answer lost", owedKnown: true, owed: []string{"notifications.agent.second"}, owedSeq: 1},
		{id: id, state: released, owedKnown: true, owed: []string{"notifications.agent.second"}, owedSeq: 1},
		{id: id, state: published, reached: []string{"notifications.agent.second"}, owedKnown: true, owed: []string{}, owedSeq: 1},
	} {
		if holds, _, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graphWrite{}); err != nil || !holds {
			t.Fatalf("record %s: holds %t, %v", result.state, holds, err)
		}
		if after := committedEvent(t, database, id); !reflect.DeepEqual(after, before) {
			t.Fatalf("record %s changed the committed event: before %v, after %v", result.state, before, after)
		}
	}
	var complete bool
	var reached, owed []string
	var queued int
	if err := database.Pool.QueryRow(t.Context(), `
		select published_at is not null, published_destinations, owed_keys,
		       (select count(*) from event_delivery_queue where id = $1)
		from event_delivery_state where id = $1
	`, id).Scan(&complete, &reached, &owed, &queued); err != nil {
		t.Fatal(err)
	}
	if !complete || !reflect.DeepEqual(reached, []string{"notifications.agent.first", "notifications.agent.second"}) || owed == nil || len(owed) != 0 || queued != 0 {
		t.Fatalf("complete %t, reached %v, owed %#v, queued %d", complete, reached, owed, queued)
	}
}

func TestDeliveryStateUnchangedOutcomeWritesNoRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	box := holding(t, Deps{Store: database})
	before := committedEvent(t, database, id)
	version := deliveryVersion(t, database, id)
	for range 2 {
		if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: released}}, box.instance, graphWrite{}); err != nil {
			t.Fatal(err)
		}
	}
	if after := deliveryVersion(t, database, id); after != version {
		t.Fatalf("unchanged release moved state xmin from %s to %s", version, after)
	}
	if after := committedEvent(t, database, id); !reflect.DeepEqual(after, before) {
		t.Fatalf("unchanged release changed the event: %v -> %v", before, after)
	}
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set owed_keys = '{}', owed_seq = 1 where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	version = deliveryVersion(t, database, id)
	if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: owedAgain, owedKnown: true, owed: []string{}, owedSeq: 1}}, box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	if after := deliveryVersion(t, database, id); after != version {
		t.Fatalf("unchanged owed snapshot moved state xmin from %s to %s", version, after)
	}
}

func TestDeliveryStateRetryTimerUsesStateOnlySchedule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	box := holding(t, Deps{Store: database})
	if delay, waiting := box.nextRetry(t.Context(), false); waiting {
		t.Fatalf("a fresh event has a retry timer: %v", delay)
	}
	delay := time.Hour
	if _, _, err := recordBatch(t.Context(), box.deps,
		[]outcome{{id: id, state: backedOff, attempts: 1, delay: &delay, failure: "retry"}},
		box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	if delay, waiting := box.nextRetry(t.Context(), false); !waiting || delay < 50*time.Minute || delay > time.Hour {
		t.Fatalf("retry timer = %v, waiting %t; want the state-only backoff", delay, waiting)
	}
	if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: published}},
		box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	if delay, waiting := box.nextRetry(t.Context(), false); waiting {
		t.Fatalf("a published event has a retry timer: %v", delay)
	}
}

func TestDeliveryStateLostTakeKeepsSingleAcksAndRefusals(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	former := holding(t, Deps{Store: database})
	current := holding(t, Deps{Store: database})
	before := committedEvent(t, database, id)
	delay := time.Hour
	result := outcome{
		id: id, state: backedOff, attempts: 9, delay: &delay, failure: "stale",
		reached:   []string{"notifications.agent.single", "notifications.agent.batched"},
		batched:   []string{"notifications.agent.batched"},
		refused:   []refusedDestination{{subject: "notifications.agent.refused", err: invalidDirectSubject}},
		owedKnown: true, owed: []string{}, owedSeq: 9,
	}
	if holds, _, err := recordBatch(t.Context(), former.deps, []outcome{result}, former.instance, graphWrite{}); err != nil || holds {
		t.Fatalf("late record: holds %t, %v", holds, err)
	}
	var reached []string
	var refused map[string]string
	var attempts int
	var owed []string
	var next *time.Time
	if err := database.Pool.QueryRow(t.Context(), `select published_destinations, refused_destinations, attempt_count, owed_keys, next_attempt_at
		from event_delivery_state where id = $1`, id).Scan(&reached, &refused, &attempts, &owed, &next); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reached, []string{"notifications.agent.single"}) || refused["notifications.agent.refused"] != invalidDirectSubject ||
		attempts != 0 || owed != nil || next != nil {
		t.Fatalf("late record reached %v, refused %v, attempts %d, owed %#v, next %v", reached, refused, attempts, owed, next)
	}
	result = outcome{id: id, state: published, reached: []string{"notifications.agent.batched"}, owedKnown: true, owed: []string{}, owedSeq: 1}
	if holds, _, err := recordBatch(t.Context(), current.deps, []outcome{result}, current.instance, graphWrite{}); err != nil || !holds {
		t.Fatalf("current record: holds %t, %v", holds, err)
	}
	if after := committedEvent(t, database, id); after != before {
		t.Fatalf("late and current records changed event: %v -> %v", before, after)
	}
}

func TestDeliveryStateFailedSettlementRollsBackGraphAndQueue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	author := model.Actor{Kind: "user", ID: "alice"}
	const role = "atomic-settlement"
	comment := seedComment(t, database, "T-1", author, "atomic settlement", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: author,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: comment, IssueKey: new("T-1"), Body: "atomic settlement", Mentions: []model.Mention{{Target: "role:" + role, Delivery: "steer"}},
		}},
	})
	box := holding(t, Deps{Store: database})
	before := committedEvent(t, database, event.ID)
	result := outcome{
		id: event.ID, state: published, reached: []string{"notifications.agent.atomic"},
		owedKnown: true, owed: []string{}, owedSeq: 1,
		recipients: []eventRecipient{{Kind: model.RecipientKindSession, Addressee: "atomic", Reason: model.RecipientReasonPublished}},
	}
	graph := deliveredGraph([]*batchEvent{{pendingEvent: pendingEvent{event: event}, outcome: result}}, nil, time.Now())
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_state_settlement() returns trigger language plpgsql as $$
		begin raise exception 'state settlement refused'; end $$;
		create trigger refuse_state_settlement before update on event_delivery_state
		for each row execute function refuse_state_settlement()
	`); err != nil {
		t.Fatal(err)
	}
	version := deliveryVersion(t, database, event.ID)
	if _, _, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graph); err == nil {
		t.Fatal("the fault control did not refuse settlement")
	}
	page := graphstore.RolePageID(role)
	var queue, recipients int
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from event_delivery_queue where id = $1),
		(select count(*) from event_recipients where event_id = $1 and addressee = 'atomic')`,
		event.ID).Scan(&queue, &recipients); err != nil {
		t.Fatal(err)
	}
	requireNoNode(t, database, graphstore.KindRole, role)
	tuples := len(history(t, database, graphstore.KindPage, page, graphstore.TuplePartOf))
	if tuples != 0 || queue != 1 || recipients != 0 || deliveryVersion(t, database, event.ID) != version {
		t.Fatalf("failed settlement left %d graph tuples, %d queue rows, %d recipients or changed state", tuples, queue, recipients)
	}
	if _, err := database.Pool.Exec(t.Context(), `drop trigger refuse_state_settlement on event_delivery_state`); err != nil {
		t.Fatal(err)
	}
	if holds, _, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graph); err != nil || !holds {
		t.Fatalf("retry: holds %t, %v", holds, err)
	}
	requireLiveNode(t, database, graphstore.KindRole, role)
	requireTuple(t, database, graphstore.KindPage, page, graphstore.TuplePartOf, graphstore.KindRole, role, true)
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_recipients
		where event_id = $1 and addressee_kind = 'session' and addressee = 'atomic'`, event.ID).Scan(&recipients); err != nil || recipients != 1 {
		t.Fatalf("successful settlement recorded %d recipients, %v; want 1", recipients, err)
	}
	if after := committedEvent(t, database, event.ID); after != before {
		t.Fatalf("settlement changed committed event: %v -> %v", before, after)
	}
}

func TestDeliveryStatePendingAndCompleteOnInsert(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var pending, complete int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (seq, type, actor, payload, notify)
		values (1, 'subscription.remove_requested', '{"kind":"system","id":"test"}', '{"pending":true}', false) returning id`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	event := appendEvent(t, database, broker, model.Event{
		Type: "message.withdrawn", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageWithdrawnEventPayload{MessageID: "state-complete", Attempt: 1,
			SessionID: "sender", Target: "session:recipient", TurnID: "turn"},
	})
	complete = event.ID
	var queued, known int
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from event_delivery_outstanding where id = any($1::bigint[])),
		(select count(*) from event_delivery_state where id = any($1::bigint[]))`, []int64{pending, complete}).Scan(&queued, &known); err != nil {
		t.Fatal(err)
	}
	if queued != 0 || known != 2 {
		t.Fatalf("pending and complete rows: queued %d, known %d", queued, known)
	}
	if _, err := database.Pool.Exec(t.Context(), `update events set payload = '{}' where id = $1`, pending); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_outstanding where id = $1`, pending).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("unpending event queued %d times: %v", queued, err)
	}
}

func TestDeliveryStateControllerWakeMovesTheStateAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `
		with written as (
			insert into events (project_key, seq, type, actor, payload, notify)
			values ('TT', 1, 'controller.feed', '{"kind":"system","id":"test"}', '{}', false)
			returning id
		), delivered as (
			insert into event_delivery_state (id, next_attempt_at) select id, now() + interval '1 hour' from written
		)
		select id from written`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	before := committedEvent(t, database, id)
	New(Deps{Store: database}).makeControllerFeedsDue(t.Context(), []string{"TT"})
	var due bool
	if err := database.Pool.QueryRow(t.Context(), `select next_attempt_at <= now() from event_delivery_state where id = $1`, id).Scan(&due); err != nil || !due {
		t.Fatalf("controller wake due %t: %v", due, err)
	}
	if committedEvent(t, database, id) != before {
		t.Fatal("the controller wake changed the event")
	}
}

func TestDeliveryStateRejectsLegacyChangesAfterStateOnlyActivation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	before := committedEvent(t, database, id)
	version := deliveryVersion(t, database, id)
	_, err := database.Pool.Exec(t.Context(),
		`update events set published_destinations = array['notifications.agent.old'] where id = $1`, id)
	if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Fatalf("state-only legacy write returned %v, want SQLSTATE 55000", err)
	}
	if committedEvent(t, database, id) != before || deliveryVersion(t, database, id) != version {
		t.Fatal("a rejected legacy write changed the event or its delivery state")
	}
}

func TestDeliveryStateRollbackRefusesUnreconciledValues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state
		set published_destinations = array['notifications.agent.new'] where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{deliveryStateOnlyDown, "20261229085819_event_delivery_state.down.sql"} {
		down, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if err := storetest.RunScript(t.Context(), database.Pool, string(down)); !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
			t.Fatalf("%s over an unreconciled event returned %v, want SQLSTATE 55000", file, err)
		}
	}
	var legacy bool
	var reached []string
	if err := database.Pool.QueryRow(t.Context(), `select (select legacy_writes from event_delivery_rollout), published_destinations
		from event_delivery_state where id = $1`, id).Scan(&legacy, &reached); err != nil || legacy ||
		!reflect.DeepEqual(reached, []string{"notifications.agent.new"}) {
		t.Fatalf("the refused rollbacks left legacy_writes %t and destinations %v, %v; want both as they stood", legacy, reached, err)
	}
}

func committedEvent(t *testing.T, database *store.Store, id int64) [3]string {
	t.Helper()
	var row [3]string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text, ctid::text, to_jsonb(e)::text from events e where id = $1`, id).Scan(&row[0], &row[1], &row[2]); err != nil {
		t.Fatal(err)
	}
	return row
}

func deliveryVersion(t *testing.T, database *store.Store, id int64) string {
	t.Helper()
	var version string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from event_delivery_state where id = $1`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}
