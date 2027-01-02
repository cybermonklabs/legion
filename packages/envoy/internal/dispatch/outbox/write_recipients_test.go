package outbox

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
