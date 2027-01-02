package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestOrdinaryBatchRemainsReadableBeforeArchitectCustodyMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, rollback string }{
		{"before either relation", `drop table public.outbox_architect_acceptances, public.outbox_architect_returns`},
		{"before the acceptance relation", `drop table public.outbox_architect_acceptances`},
		{"before the reoffer column", `alter table public.outbox_architect_returns drop column retry_reason`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			seeded := seedUnpublishedEvents(t, database, broker, 2)
			if _, err := database.Pool.Exec(ctx, tc.rollback); err != nil {
				t.Fatal(err)
			}
			deps := Deps{Store: database, ControllerDeliveryGate: true}
			pending, stopped, _, err := readBatch(ctx, deps, holding(t, deps).instance)
			if err != nil || stopped || !slices.Equal(pendingIDs(pending), seeded) {
				t.Fatalf("ordinary batch on old schema: got %v, want %v, stopped=%v, error=%v", pendingIDs(pending), seeded, stopped, err)
			}
		})
	}
}

func TestReadingABatchWritesNoRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	seeded := seedUnpublishedEvents(t, database, broker, 3)

	deps := Deps{Store: database}
	holder := holding(t, deps).instance
	for read := range 2 {
		pending, stopped, _, err := readBatch(ctx, deps, holder)
		if err != nil || stopped {
			t.Fatalf("read %d: stopped=%v err=%v", read, stopped, err)
		}
		if ids := pendingIDs(pending); !slices.Equal(ids, seeded) {
			t.Fatalf("read %d found %v, want the seeded %v", read, ids, seeded)
		}
	}
	var written int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from event_delivery where next_attempt_at is not null or attempt_count <> 0`).Scan(&written); err != nil {
		t.Fatalf("read the events' retry state: %v", err)
	}
	if written != 0 {
		t.Fatalf("%d events had their retry state written by a read", written)
	}
}

func TestAPendingEventIsNeverRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "subscription.remove_requested",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.SubscriptionRemovedEventPayload{
			SessionID: "session-removed",
			By:        model.Actor{Kind: "user", ID: "alice"},
			Topics:    []string{"notifications.dispatch.issue.T-1"},
			Pending:   true,
		},
	})
	ready := seedUnpublishedEvents(t, database, broker, 1)

	deps := Deps{Store: database}
	pending, stopped, _, err := readBatch(ctx, deps, holding(t, deps).instance)
	if err != nil || stopped {
		t.Fatalf("read past the pending command: stopped=%v err=%v", stopped, err)
	}
	if ids := pendingIDs(pending); !slices.Equal(ids, ready) {
		t.Fatalf("the batch read %v, want only the ready event %v", ids, ready)
	}
}

func TestAnEventThatIsNotDueIsReadOnlyAsABlockerOfItsOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:reviewer"
	seedIssue(t, database, "T-1", &route)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'Other issue', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create the other issue: %v", err)
	}
	message := func(issue, body string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new(issue), Body: body}},
		})
	}
	waiting := message("T-1", "waiting")
	otherWaiting := message("T-2", "other waiting")
	if _, err := database.Pool.Exec(ctx, `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour', attempt_count = 1,
		       published_destinations = array['notifications.dispatch.issue.TT.T-1.message.created']
		where id = $1
	`, waiting.ID); err != nil {
		t.Fatalf("back the first event off: %v", err)
	}
	if _, err := database.Pool.Exec(ctx,
		`update event_delivery_state set next_attempt_at = now() + interval '1 hour', attempt_count = 1 where id = $1`, otherWaiting.ID); err != nil {
		t.Fatalf("back the other issue's event off: %v", err)
	}
	fresh := message("T-1", "fresh")

	deps := Deps{Store: database}
	pending, _, _, err := readBatch(ctx, deps, holding(t, deps).instance)
	if err != nil {
		t.Fatalf("read the batch: %v", err)
	}
	if ids := pendingIDs(pending); !slices.Equal(ids, []int64{waiting.ID, fresh.ID}) {
		t.Fatalf("the batch read %v, want T-1's waiting event and its fresh one, and nothing of T-2", ids)
	}
	if pending[0].due || !pending[1].due {
		t.Fatalf("due = %v, %v, want the waiting event not due and the fresh one due", pending[0].due, pending[1].due)
	}

	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher}).scan(ctx, unfenced{})
	want := []string{"notifications.dispatch.issue.TT.T-1.message.created"}
	if got := topicsOf(publisher.all()); !slices.Equal(got, want) {
		t.Fatalf("sent %v, want %v: the fresh event's route waits on the earlier event", got, want)
	}
	var waitingUntil, freshUntil time.Time
	var freshAttempts int
	if err := database.Pool.QueryRow(ctx, `
		select w.next_attempt_at, f.next_attempt_at, f.attempt_count
		from event_delivery w, event_delivery f where w.id = $1 and f.id = $2
	`, waiting.ID, fresh.ID).Scan(&waitingUntil, &freshUntil, &freshAttempts); err != nil {
		t.Fatalf("read the two events: %v", err)
	}
	if !freshUntil.Equal(waitingUntil) || freshAttempts != 0 {
		t.Fatalf("the fresh event waits until %v with %d attempts, want the earlier event's %v and none", freshUntil, freshAttempts, waitingUntil)
	}
	if destinations, _ := publishedDestinations(t, database, fresh.ID); !slices.Equal(destinations, want) {
		t.Fatalf("the fresh event recorded %v, want %v", destinations, want)
	}
}

func TestADueEventPastItsOwnersWindowWaitsOnTheWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	waiting := seedUnpublishedEvents(t, database, broker, batchSize)
	if _, err := database.Pool.Exec(ctx, `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour' + make_interval(secs => id), attempt_count = 1
		where id = any($1)
	`, waiting); err != nil {
		t.Fatalf("back the window off: %v", err)
	}
	past := seedUnpublishedEvents(t, database, broker, 1)

	publisher := &recordingPublisher{}
	outbox := holding(t, Deps{Store: database, Publisher: publisher})
	outbox.scan(ctx, unfenced{})
	if sent := publisher.all(); len(sent) != 0 {
		t.Fatalf("sent %d envelopes, want none: the due event is past its owner's window", len(sent))
	}
	var pastUntil, earliest time.Time
	if err := database.Pool.QueryRow(ctx, `
		select (select next_attempt_at from event_delivery where id = $1),
		       (select min(next_attempt_at) from event_delivery where id = any($2))
	`, past[0], waiting).Scan(&pastUntil, &earliest); err != nil {
		t.Fatalf("read the events: %v", err)
	}
	if !pastUntil.Equal(earliest) {
		t.Fatalf("the event past the window waits until %v, want the window's earliest back-off %v", pastUntil, earliest)
	}
	if wait, ok := outbox.nextRetry(ctx, false); !ok || wait < 50*time.Minute {
		t.Fatalf("the next retry is due in %v (%v), want the window's back-off, about an hour away", wait, ok)
	}
}

func TestWorkUsesTheNextRankedArchitectWhenTheFirstIsAController(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	gate := rig.serveDeliveryAuthority(t, nil)
	const issue, other = "TT-1", "ses_still_eligible_architect"
	seedIssue(t, rig.database, issue, nil)
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven, works_step)
		values ($1, 'architect', $2, 'primary-architect', true, true),
		       ($1, 'architect', $3, 'second-architect', true, false)`, issue, feedHolder, other); err != nil {
		t.Fatal(err)
	}
	first := rig.receiver(t, feedHolder)
	second := rig.receiver(t, other)
	deps := rig.deps()
	deps.ControllerDeliveryGate = true
	outbox := holding(t, deps)
	send := func(body string) model.Event {
		t.Helper()
		actor := model.Actor{Kind: "user", ID: "alice"}
		comment := seedComment(t, rig.database, issue, actor, body, nil)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new(issue), Type: "comment.created", Actor: actor, Notify: true,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment, Body: body}},
		})
		outbox.scan(ctx, unfenced{})
		return event
	}
	initial := send("Work for the first architect")
	if got := first.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(initial.ID) {
		t.Fatalf("first-ranked architect received %v, want the first fact %d", got, initial.ID)
	}
	if got := second.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("second-ranked architect received %v while the first was eligible, want zero", got)
	}
	if err := rig.claimWithDeliveryAuthority(ctx, gate, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true}); err != nil {
		t.Fatal(err)
	}
	later := send("Work for the first eligible architect")
	if got := first.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(initial.ID) {
		t.Fatalf("first-ranked architect's inbox holds %v after its controller claim, want only its earlier fact %d", got, initial.ID)
	}
	if got := second.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(later.ID) {
		t.Fatalf("eligible second-ranked architect received %v, want fact %d once", got, later.ID)
	}
	if publishedAt(t, rig.database, later.ID) == nil {
		t.Fatal("the fact remains unpublished with an eligible architect")
	}
}

func TestAVacantArchitectDoesNotArmAnOverdueRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "TT-1", nil)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update issues set labels = array['legion'] where key = 'TT-1'`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank, parent_key)
	      values ('TT-2', 'TT', 2, 'Child', '{"kind":"user","id":"alice"}', 'V', 'TT-1')`)
	fact := appendEvent(t, database, broker, model.Event{
		IssueKey: new("TT-1"), Type: "child.status", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ChildStatusEventPayload{ChildKey: "TT-2", From: "todo", To: "in_progress"},
	})
	const session = "ses_retry_architect"
	subject := contracts.LegacyAgentSubject(session)
	publisher := &countingPublisher{failTopics: map[string]error{subject: errors.New("no responders")}}
	outbox := holding(t, Deps{Store: database, Broker: broker, Publisher: publisher, ControllerDeliveryGate: true})
	outbox.scan(ctx, unfenced{})
	exec(`insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven)
	      values ('TT-1', 'architect', $1, 'retry-architect-claim', true)`, session)
	outbox.scan(ctx, unfenced{})
	var failures int
	for _, topic := range publisher.attempted() {
		if topic == subject {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("expected one attempt to send the held fact to the architect, got %d", failures)
	}
	var dueID int64
	if err := database.Pool.QueryRow(ctx, `
		update event_delivery_state set next_attempt_at = now() - interval '1 second'
		where id = $1 and published_at is null and next_attempt_at is not null returning id
	`, fact.ID).Scan(&dueID); err != nil {
		t.Fatalf("make the recorded architect retry due: %v", err)
	}
	if wait, ok := outbox.nextRetry(ctx, false); !ok || wait != 0 {
		t.Fatalf("retry for the present architect: (%v, %v), want immediate", wait, ok)
	}
	exec(`delete from issue_role_session_holders where issue_key = 'TT-1' and session = $1`, session)
	if wait, ok := outbox.nextRetry(ctx, false); ok {
		t.Errorf("retry for the departed architect: (%v, %v), want no timer", wait, ok)
	}
	ordinary := appendEvent(t, database, broker, model.Event{
		IssueKey: new("TT-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueEventPayload{},
	})
	exec(`update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1`, ordinary.ID)
	if wait, ok := outbox.nextRetry(ctx, false); !ok || wait < 50*time.Minute {
		t.Errorf("ordinary retry with a vacant architect: (%v, %v), want the retry about an hour away", wait, ok)
	}
}

func pendingIDs(pending []pendingEvent) []int64 {
	ids := make([]int64, 0, len(pending))
	for _, item := range pending {
		ids = append(ids, item.event.ID)
	}
	return ids
}

func seedUnpublishedEvents(t *testing.T, database *store.Store, broker *events.Broker, count int) []int64 {
	t.Helper()
	ids := make([]int64, 0, count)
	for index := range count {
		event := appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "message.created",
			Actor:    model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{
				ID: fmt.Sprintf("message-%d", index), IssueKey: new("T-1"), Body: "read me",
			}},
		})
		ids = append(ids, event.ID)
	}
	return ids
}
