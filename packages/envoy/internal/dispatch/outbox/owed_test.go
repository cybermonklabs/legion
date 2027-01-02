package outbox

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/roleresolution"
)

var backlogAlice = model.Actor{Kind: "user", ID: "alice"}

func messagesOn(t *testing.T, database *store.Store, key string, count int) []model.Event {
	t.Helper()
	written := make([]model.Event, count)
	for index := range written {
		written[index] = model.Event{
			IssueKey: new(key), Type: "message.created", Actor: backlogAlice,
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: "owed"}},
		}
	}
	return appendEvents(t, database, events.NewBroker(), written...)
}

func oweDelivery(t *testing.T, database *store.Store, eventID *int64, session string, since time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, created_at)
		values ('message', $1, 'session:' || $2::text, 1, $3, $2::text, 'direct', 'steer', 'key', $4)
	`, uuid.New(), session, eventID, since); err != nil {
		t.Fatalf("owe session %s a delivery: %v", session, err)
	}
}

func requireOldestOwed(t *testing.T, deps Deps, state string, want *Owed) {
	t.Helper()
	got, err := OldestOwed(t.Context(), deps)
	if err != nil {
		t.Fatalf("%s: %v", state, err)
	}
	if (got == nil) != (want == nil) {
		t.Fatalf("%s: the oldest owed is %+v, want %+v", state, got, want)
	}
	if want == nil {
		return
	}
	if got.EventID != want.EventID || got.Owner != want.Owner || !got.Since.Equal(want.Since) || got.ObservedAt.IsZero() ||
		!slices.Equal(got.Destinations, want.Destinations) {
		t.Fatalf("%s: the oldest owed is %+v, want %+v", state, got, want)
	}
}

// The oldest thing owed names its event, its owner and the destinations it still owes and no
// others, each once: the ones the oldest event has not reached, then an expired role copy that
// outlasts its published event, then a delivery that names no event. Nothing owed is nil, and a
// canceled or blocked read is an error with nothing beside it.
func TestOldestOwedNamesWhatIsStillOwed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	deps := withHeldRoles(Deps{Store: database})
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	requireOldestOwed(t, deps, "nothing owed", nil)
	seedIssue(t, database, "T-1", new("session:s1"))
	first := messagesOn(t, database, "T-1", 1)[0]
	messagesOn(t, database, "T-1", 1)
	s1 := OwedDestination{Kind: sendSession, Key: contracts.LegacyAgentSubject("s1")}
	s2 := OwedDestination{Kind: sendIntent, Key: contracts.LegacyAgentSubject("s2")}
	owed := &Owed{EventID: first.ID, Owner: "T-1", Since: first.CreatedAt, Destinations: []OwedDestination{{Kind: sendOwnerTopic, Key: model.OwedTopicFamily}, s1}}
	requireOldestOwed(t, deps, "an event no batch has read", owed)

	exec("record the owner's topics as reached", `update event_delivery_state set published_destinations = $2 where id = $1`, first.ID,
		[]string{"notifications.dispatch.issue.T-1.message.created", contracts.DispatchIssueSubject("TT", "T-1", "message.created")})
	owed.Destinations = []OwedDestination{s1}
	requireOldestOwed(t, deps, "an event that reached its owner's topics", owed)

	oweDelivery(t, database, &first.ID, "s2", first.CreatedAt)
	oweDelivery(t, database, &first.ID, "s2", first.CreatedAt)
	owed.Destinations = []OwedDestination{s1, s2}
	requireOldestOwed(t, deps, "an event with two deliveries to one session", owed)
	exec("settle the event's deliveries", `update delivery_intents set state = 'sent', settled_at = now()`)

	exec("publish every event", `update event_delivery_state set published_at = now()`)
	exec("expire a role's copy of the first event", `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, received_at)
		values ($1, 'reviewer', 1, 1, 'key', now(), now(), $2)`, first.ID, first.CreatedAt)
	owed.Destinations = []OwedDestination{{Kind: sendRoleKept, Key: contracts.RoleTopicPrefix + "reviewer"}}
	requireOldestOwed(t, deps, "an expired role copy", owed)

	exec("settle the copy", `update outbox_role_copy_expiries set settled_at = now(), outcome = 'skipped'`)
	oweDelivery(t, database, nil, "s2", first.CreatedAt)
	alone := &Owed{Since: first.CreatedAt, Destinations: []OwedDestination{s2}}
	requireOldestOwed(t, deps, "a delivery that names no event", alone)

	ended, end := context.WithCancel(ctx)
	end()
	if got, err := OldestOwed(ended, deps); err == nil || got != nil {
		t.Fatalf("a canceled read answered %+v and %v, want an error alone", got, err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `lock table issues in access exclusive mode`); err != nil {
		t.Fatalf("lock the issues: %v", err)
	}
	bounded, endRead := context.WithTimeout(ctx, 100*time.Millisecond)
	defer endRead()
	if got, err := OldestOwed(bounded, deps); got != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a blocked read answered %+v and %v, want its deadline alone", got, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("release the issues: %v", err)
	}
	requireOldestOwed(t, deps, "after the blocked read", alone)
}

func TestACopyBesideAMentionKeptForItsSessionsRoleIsNotOwed(t *testing.T) {
	t.Parallel()
	const reader, role = "s-kept-reader", "kept-reviewer"
	const target = "role:" + role
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", new("session:"+reader))
	comment := seedThreadComment(t, database, "T-1", "", backlogAlice, nil)
	event := appendCommentEvent(t, database, broker, "comment.created", backlogAlice, model.Comment{
		ID: comment, Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
	})
	seedDelivery(t, database, comment, target, "", model.DeliveryStateSent)
	if _, err := database.Pool.Exec(t.Context(), `update comment_deliveries set state = 'queued' where comment_id = $1`, comment); err != nil {
		t.Fatalf("keep the mention: %v", err)
	}
	seedIntents(t, database, event, comment)
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set published_destinations = $2 where id = $1`, event.ID, []string{
		contracts.LegacyDispatchIssueSubject("T-1", "comment.created"), contracts.DispatchIssueSubject("TT", "T-1", "comment.created"),
	}); err != nil {
		t.Fatalf("record the owner's topics as reached: %v", err)
	}
	holders := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: newStandInListener(t, nil, map[string]string{role: reader})}
	recordHolderAtSend(t, database, comment, reader, new(int64(holders.listener.epochOf(role))))
	counted := Deps{Store: database, RoleHolders: holders, Sessions: holders}
	requireOldestOwed(t, counted, "before the batch", nil)
	requireUnsent(t, counted, "before the batch", map[string]int64{})
	unread := counted
	unread.RoleHolders = unreadableRoleClaims{}
	if got, err := OldestOwed(t.Context(), unread); got != nil || !errors.Is(err, errRoleBucketUnreachable) {
		t.Errorf("with the role's holder unread the count answered %+v and %v, want the failed read alone", got, err)
	}

	publisher, sender := &recordingPublisher{}, &toldRoles{}
	holding(t, Deps{
		Store: database, RoleHolders: holders, Sessions: holders, Publisher: publisher, Broker: broker, RoleSender: sender,
	}).scan(t.Context(), unfenced{})
	if sent := publisher.all(); len(sent) != 0 || len(sender.requests()) != 0 {
		t.Errorf("the batch sent %+v, and %d messages through the role service, want none", sent, len(sender.requests()))
	}
	if publishedAt(t, database, event.ID) == nil {
		t.Error("the batch left the event unpublished")
	}
	requireOldestOwed(t, counted, "after the batch", nil)
}
