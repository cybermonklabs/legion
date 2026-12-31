package outbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func unsubscribeEvent(kind model.EventPayload[model.SubscriptionRemovedEventPayload], actor model.Actor) model.Event {
	return kind.New(model.Event{}, actor, model.SubscriptionRemovedEventPayload{
		SessionID: "planner", By: actor, Topics: []string{"notifications.dispatch.issue.T-1.>"},
	})
}

func halfDoneUnsubscribe(actor model.Actor) model.Event {
	return model.SubscriptionRemoveRequested.New(model.Event{}, actor, model.SubscriptionRemovedEventPayload{
		SessionID: "planner", By: actor, Topics: []string{"notifications.dispatch.issue.T-1.>"}, Pending: true,
	})
}

func sentOfEvent(t *testing.T, rig *roleRig, id int64) []contracts.Envelope {
	t.Helper()
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	var sent []contracts.Envelope
	for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
		message, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
		if err != nil {
			t.Fatalf("read message %d: %v", seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode message %d on %s: %v", seq, message.Subject, err)
		}
		if item.SourceEventID == fmt.Sprint(id) {
			item.Topic = message.Subject
			sent = append(sent, item)
		}
	}
	return sent
}

func TestAnUnsubscribeRequestGoesOutAsTheRemovalToItsSessionWhoeverMadeIt(t *testing.T) {
	t.Parallel()
	person := model.Actor{Kind: "user", ID: "alice"}
	itself := model.Actor{Kind: "session", ID: "planner"}
	another := model.Actor{Kind: "session", ID: "reviewer"}
	underPersonScope := model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{
		Session: "reviewer", SessionProven: true, Scopes: []string{model.ScopePerson},
	}}
	issue := []string{
		contracts.LegacyDispatchIssueSubject("T-1", "subscription.removed"),
		contracts.DispatchIssueSubject("TT", "T-1", "subscription.removed"),
	}
	document := []string{"notifications.dispatch.document.TT.plan.subscription.removed"}
	const pendingIsFalse = "a request that says pending is false"
	planner, route := contracts.LegacyAgentSubject("planner"), contracts.LegacyAgentSubject("router")
	for _, tc := range []struct {
		name       string
		event      model.Event
		onDocument bool
		route      string
		want       []string
	}{
		{"a person's request", unsubscribeEvent(model.SubscriptionRemoveRequested, person), false, "router", append(slices.Clone(issue), route, planner)},
		{"a person's request for the session of the issue's route", unsubscribeEvent(model.SubscriptionRemoveRequested, person), false, "planner", append(slices.Clone(issue), planner)},
		{"the session's own request", unsubscribeEvent(model.SubscriptionRemoveRequested, itself), false, "router", append(slices.Clone(issue), planner)},
		{"another session's request", unsubscribeEvent(model.SubscriptionRemoveRequested, another), false, "router", append(slices.Clone(issue), planner)},
		{"a session's request under the person scope", unsubscribeEvent(model.SubscriptionRemoveRequested, underPersonScope), false, "router", append(slices.Clone(issue), route, planner)},
		{pendingIsFalse, unsubscribeEvent(model.SubscriptionRemoveRequested, itself), false, "router", append(slices.Clone(issue), planner)},
		{"a person's request on a project document", unsubscribeEvent(model.SubscriptionRemoveRequested, person), true, "router", append(slices.Clone(document), planner)},
		{"the session's own request on a project document", unsubscribeEvent(model.SubscriptionRemoveRequested, itself), true, "router", append(slices.Clone(document), planner)},
		{"an older build's half-done request", halfDoneUnsubscribe(person), false, "router", nil},
		{"a removal that a person stored", unsubscribeEvent(model.SubscriptionRemoved, person), false, "router", append(slices.Clone(issue), route, planner)},
		{"a removal that the session stored", unsubscribeEvent(model.SubscriptionRemoved, itself), false, "router", issue},
		{"a removal that another session stored", unsubscribeEvent(model.SubscriptionRemoved, another), false, "router", issue},
	} {
		for reading, unmarked := range map[string]bool{"with the rows its write recorded": false, "with no recorded rows": true} {
			t.Run(tc.name+", "+reading, func(t *testing.T) {
				t.Parallel()
				rig := newRoleRig(t)
				if !unmarked {
					rig.broker.RecordRecipients()
				}
				seedIssue(t, rig.database, "T-1", new("session:"+tc.route))
				event := tc.event
				if tc.onDocument {
					event.ArtifactID = new(seedDocument(t, rig.database, nil, "plan", person))
				} else {
					event.IssueKey = new("T-1")
				}
				event = appendEvent(t, rig.database, rig.broker, event)
				if tc.name == pendingIsFalse {
					if _, err := rig.database.Pool.Exec(t.Context(), `update events set payload = payload || '{"pending": false}' where id = $1`, event.ID); err != nil {
						t.Fatal(err)
					}
				}
				after := appendEvent(t, rig.database, rig.broker, model.Event{
					IssueKey: new("T-1"), Type: "issue.updated", Actor: another, Payload: model.IssueEventPayload{},
				})
				deps := rig.deps()
				deps.Listen = rig.database.Pool.Listener
				stop := runDeps(t, deps)
				defer stop()
				waitFor(t, "the later event published", func() bool { return publishedAt(t, rig.database, after.ID) != nil })
				if tc.want != nil {
					waitFor(t, "the event published", func() bool { return publishedAt(t, rig.database, event.ID) != nil })
				} else if at := publishedAt(t, rig.database, event.ID); at != nil {
					t.Errorf("the half-done request is marked published at %s", at)
				}

				var topics []string
				for _, item := range sentOfEvent(t, rig, event.ID) {
					topics = append(topics, item.Topic)
					var sent struct {
						Type    string                                `json:"type"`
						Payload model.SubscriptionRemovedEventPayload `json:"payload"`
					}
					if err := json.Unmarshal([]byte(item.Payload), &sent); err != nil {
						t.Fatalf("decode the message on %s: %v", item.Topic, err)
					}
					if item.EventID != fmt.Sprintf("dispatch-%d", event.ID) || sent.Type != "subscription.removed" ||
						sent.Payload.SessionID != "planner" {
						t.Errorf("the message on %s is %s of type %s for session %q, want dispatch-%d as subscription.removed for planner",
							item.Topic, item.EventID, sent.Type, sent.Payload.SessionID, event.ID)
					}
				}
				slices.Sort(topics)
				want := slices.Sorted(slices.Values(tc.want))
				if !slices.Equal(topics, want) {
					t.Errorf("sent on %q, want %q", topics, want)
				}
				var stored string
				if err := rig.database.Pool.QueryRow(t.Context(), `select type from events where id = $1`, event.ID).Scan(&stored); err != nil || stored != tc.event.Type {
					t.Errorf("the stored type is %q (%v), want %q as written", stored, err, tc.event.Type)
				}
				if tc.want == nil {
					var rows int
					if err := rig.database.Pool.QueryRow(t.Context(),
						`select count(*) from event_recipients where event_id = $1 and addressee = 'planner'`, event.ID).Scan(&rows); err != nil || rows != 0 {
						t.Errorf("the half-done request has %d recipient rows for its session (%v), want none", rows, err)
					}
					return
				}

				chosen, err := SelectWriteDestinations(t.Context(), t.Context, rig.deps(), []int64{event.ID})
				if err != nil || len(chosen) != 1 {
					t.Fatalf("select the write's destinations: %+v (%v)", chosen, err)
				}
				chosenTopics := slices.Clone(chosen[0].Subjects)
				for _, item := range chosen[0].Items {
					chosenTopics = append(chosenTopics, contracts.LegacyAgentSubject(item.ID))
				}
				slices.Sort(chosenTopics)
				if !slices.Equal(chosenTopics, want) {
					t.Errorf("the write's answer names %q, want %q", chosenTopics, want)
				}
			})
		}
	}
}

func TestTheEnvelopeOfAnUnsubscribeRequestIsTheRemovals(t *testing.T) {
	t.Parallel()
	itself := model.Actor{Kind: "session", ID: "planner"}
	for _, tc := range []struct {
		name  string
		event model.Event
		want  string
	}{
		{"a request", unsubscribeEvent(model.SubscriptionRemoveRequested, itself), "subscription.removed"},
		{"an older build's half-done request", halfDoneUnsubscribe(itself), "subscription.remove_requested"},
	} {
		event := tc.event
		event.ID, event.IssueKey, event.Project = 7, new("T-1"), "TT"
		item, subjects, err := Envelope(event, "")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want := []string{contracts.LegacyDispatchIssueSubject("T-1", tc.want), contracts.DispatchIssueSubject("TT", "T-1", tc.want)}
		if item.Topic != want[0] || !slices.Equal(subjects, want) {
			t.Errorf("%s: topic %q on %q, want %q", tc.name, item.Topic, subjects, want)
		}
		var sent model.Event
		if err := json.Unmarshal([]byte(item.Payload), &sent); err != nil || sent.Type != tc.want {
			t.Errorf("%s: the message is of type %q (%v), want %q", tc.name, sent.Type, err, tc.want)
		}
	}
}
