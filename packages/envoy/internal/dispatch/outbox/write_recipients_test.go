package outbox

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestWriteRecipientSelectionKeepsAgentAnswerPartiesWithoutNotify(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	ask := seedAsk(t, database, "T-1", model.Actor{Kind: "user", ID: "alice"}, "Ship it?")
	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "writer"},
		Payload: answeredPayload(model.Ask{ID: ask}, "session:recipient", "role:reviewer"),
	})
	if event.Notify {
		t.Fatal("a session's answer notifies, want one that does not")
	}
	chosen, err := SelectWriteDestinations(t.Context(), t.Context, withHeldRoles(Deps{Store: database}), []int64{event.ID})
	if err != nil || len(chosen) != 1 {
		t.Fatalf("the write's answer = %+v (%v), want the destinations of one event", chosen, err)
	}
	var named []recipientKey
	for _, recipient := range chosen[0].Items {
		named = append(named, recipientKey{recipient.Kind, recipient.ID})
	}
	want := []recipientKey{{model.RecipientKindSession, "recipient"}, {model.RecipientKindRole, "reviewer"}}
	if len(chosen[0].Subjects) != 1 || !slices.Equal(named, want) {
		t.Fatalf("the write's answer lists subjects %q and recipients %v, want the owner's topic and %v", chosen[0].Subjects, named, want)
	}
}

func TestTheReportOfAnUnsubscribeNamesNobody(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", new("session:router"))
	itself := model.Actor{Kind: "session", ID: "planner"}
	for _, tc := range []struct {
		name     string
		actor    model.Actor
		reported bool
		names    bool
	}{
		{"a session's report", itself, true, false},
		{"a removal that an older build stored", model.Actor{Kind: "user", ID: "alice"}, false, true},
	} {
		event := appendEvent(t, rig.database, rig.broker, model.SubscriptionRemoved.New(model.Event{IssueKey: new("T-1")}, tc.actor, model.SubscriptionRemovedEventPayload{
			SessionID: "planner", By: tc.actor, Topics: []string{"notifications.dispatch.issue.T-1.>"}, RequestEventID: 1, Reported: tc.reported,
		}))
		chosen, err := SelectWriteDestinations(t.Context(), t.Context, rig.deps(), []int64{event.ID})
		if err != nil || len(chosen) != 1 {
			t.Fatalf("%s: %+v (%v), want the destinations of one event", tc.name, chosen, err)
		}
		if named := len(chosen[0].Subjects)+len(chosen[0].Items) > 0; named != tc.names {
			t.Errorf("%s: the write's answer names topics %q and recipients %+v, want some: %v", tc.name, chosen[0].Subjects, chosen[0].Items, tc.names)
		}
	}
}

func TestWriteRecipientSelectionListsADispatchFormDestinationAsRouted(t *testing.T) {
	topic := "notifications.dispatch.issue.TT.T-1.comment.created"
	var answer model.WriteEventDestinations
	for _, subject := range []string{
		topic, contracts.LegacyAgentSubject("s1"), dispatchForm(t, contracts.NoProject, "s2"), dispatchForm(t, "TT", "s3"),
	} {
		routedTo(&answer, subject)
	}
	want := []model.WriteRecipient{
		{Kind: "session", ID: "s1", State: "routed"},
		{Kind: "session", ID: "s2", State: "routed"},
		{Kind: "session", ID: "s3", State: "routed"},
	}
	if !reflect.DeepEqual(answer.Subjects, []string{topic}) || !reflect.DeepEqual(answer.Items, want) {
		t.Fatalf("the answer lists subjects %v and recipients %+v, want %v and %+v", answer.Subjects, answer.Items, []string{topic}, want)
	}
}

// The deletion pass runs between a write and its repeat, so the repeat says that it is no longer known whom the write told
// exactly where the pass may have deleted a row of the event.
func TestARepeatedWriteKnowsWhomItToldWhileThePassKeepsEveryRow(t *testing.T) {
	t.Parallel()
	agent, person, follower := model.Actor{Kind: "session", ID: "writer"}, model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: "recipient"}
	for _, row := range []struct {
		name           string
		actor          model.Actor
		comment, waits bool
		age            time.Duration
		known          bool
	}{
		{name: "an old event that still waits for its publish", actor: agent, waits: true, age: 240 * time.Hour, known: true},
		{name: "a published event younger than the limit", actor: agent, age: 24 * time.Hour, known: true},
		{name: "an old published event of a comment", actor: agent, comment: true, age: 240 * time.Hour, known: true},
		{name: "a person's words, whose role row still stands", actor: person, age: 96 * time.Hour, known: true},
		{name: "a published event past the limit", actor: agent, age: 26 * time.Hour},
		{name: "a person's words, whose role row is past its own limit", actor: person, age: 98 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			ask := seedAsk(t, database, "T-1", follower, "Ship it?")
			written := model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: row.actor,
				Payload: answeredPayload(model.Ask{ID: ask}, "role:reviewer")}
			if row.comment {
				written.Type, written.Payload = "comment.created", model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString(), AskID: &ask}}
			}
			event := appendEvent(t, database, events.NewBroker(), written)
			answer := func() ([]recipientKey, error) {
				t.Helper()
				chosen, err := SelectWriteDestinations(ctx, t.Context, withHeldRoles(Deps{Store: database}), []int64{event.ID})
				if len(chosen) != 1 {
					t.Fatalf("the write's answer = %+v (%v), want the destinations of one event", chosen, err)
				}
				var named []recipientKey
				for _, recipient := range chosen[0].Items {
					named = append(named, recipientKey{recipient.Kind, recipient.ID})
				}
				return named, err
			}
			first, err := answer()
			if err != nil || !slices.Contains(first, recipientKey{model.RecipientKindSession, follower.ID}) {
				t.Fatalf("the first answer names %v (%v), want the follower of the ask among them", first, err)
			}

			created := time.Now().Add(-row.age)
			if _, err := database.Pool.Exec(ctx, `update events set created_at = $2 where id = $1`, event.ID, created); err != nil {
				t.Fatalf("date the event %s ago: %v", row.age, err)
			}
			if !row.waits {
				if _, err := database.Pool.Exec(ctx, `update event_delivery_state set published_at = $2 where id = $1`, event.ID, created); err != nil {
					t.Fatalf("publish the event %s ago: %v", row.age, err)
				}
			}
			deleted, err := store.DeleteUnlistedRecipients(ctx, database.Pool, time.Now().Add(-store.RecipientsKept), func() bool { return false })
			if err != nil || (deleted == 0) != row.known {
				t.Fatalf("the pass deleted %d rows (%v), want some: %t", deleted, err, !row.known)
			}

			again, err := answer()
			if row.known && (err != nil || !slices.Equal(again, first)) {
				t.Errorf("the repeat names %v (%v), want the %v of the first answer", again, err, first)
			}
			if !row.known && (err == nil || !strings.Contains(err.Error(), "is unknown")) {
				t.Errorf("the repeat names %v (%v), want it to say that whom else the event reached is unknown", again, err)
			}
		})
	}
}
