package outbox

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnIssueEventIsStoredOnceUnderItsProjectsName(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	client, reader, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	actor := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, database, "T-1", nil)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('QQ', 'Other project', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('Q-1', 'QQ', 1, 'Other issue', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed another project and its issue: %v", err)
	}
	linked := seedDocument(t, database, new("T-1"), "spec", actor)
	unlinked := seedDocument(t, database, nil, "notes", actor)
	issue := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "issue.updated", Actor: actor,
		Payload: map[string]any{"project": "QQ", "project_key": "QQ"},
	})
	document := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "artifact.version", Actor: actor,
		Payload: map[string]any{"artifact_id": linked},
	})
	other := appendEvent(t, database, broker, model.Event{
		IssueKey: new("Q-1"), Type: "issue.updated", Actor: actor,
		Payload: map[string]any{"project": "TT", "project_key": "TT"},
	})
	project := appendEvent(t, database, broker, model.Event{
		ProjectKey: new("TT"), Type: "project.updated", Actor: actor, Payload: map[string]any{},
	})
	projectDoc := appendEvent(t, database, broker, model.Event{
		ArtifactID: &unlinked, Type: "artifact.version", Actor: actor, Payload: map[string]any{"artifact_id": unlinked},
	})
	if _, err := database.Pool.Exec(ctx, `alter table events drop constraint events_issue_key_fkey`); err != nil {
		t.Fatalf("allow the orphaned test event: %v", err)
	}
	var orphanID int64
	if err := database.Pool.QueryRow(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ORPH-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"project":"TT","project_key":"TT"}', false)
		returning id
	`).Scan(&orphanID); err != nil {
		t.Fatalf("insert the orphaned event: %v", err)
	}

	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})

	want := map[string]int64{
		"notifications.dispatch.issue.TT.T-1.issue.updated":         issue.ID,
		"notifications.dispatch.issue.TT.T-1.artifact.version":      document.ID,
		"notifications.dispatch.issue.QQ.Q-1.issue.updated":         other.ID,
		"notifications.dispatch.issue.ORPH-1.issue.updated":         orphanID,
		"notifications.dispatch.project.TT.project.updated":         project.ID,
		"notifications.dispatch.document.TT.notes.artifact.version": projectDoc.ID,
	}
	got := map[string]int64{}
	issueMessages := 0
	for _, message := range streamMessages(t, reader) {
		if strings.HasPrefix(message.Subject, contracts.DispatchIssueTopicPrefix) {
			issueMessages++
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode %s: %v", message.Subject, err)
		}
		got[message.Subject] = sourceEventID(t, item)
		eventID := fmt.Sprintf("dispatch-%d", got[message.Subject])
		if item.Topic != message.Subject || item.Source != "dispatch" || item.EventID != eventID || item.DedupeKey != eventID {
			t.Errorf("the message on %s carries %+v, want the envelope of %s with that topic", message.Subject, item, eventID)
		}
		if id := message.Header.Get(natsgo.MsgIdHdr); id != eventID+":"+message.Subject {
			t.Errorf("the message on %s is stored under the id %q, want %q", message.Subject, id, eventID+":"+message.Subject)
		}
	}
	if issueMessages != 4 {
		t.Errorf("the stream holds %d issue messages, want one for each of the four issue events", issueMessages)
	}
	if !maps.Equal(got, want) {
		t.Errorf("the stream holds the events %v by subject, want %v", got, want)
	}
}

func TestAnEventThatAnOlderBuildHalfSentIsFinished(t *testing.T) {
	t.Parallel()
	legacy := contracts.LegacyDispatchIssueSubject("T-1", "issue.updated")
	canonical := contracts.DispatchIssueSubject("TT", "T-1", "issue.updated")
	for _, tc := range []struct {
		name, recorded     string
		sent, destinations []string
	}{
		{"the old name went out", legacy, []string{canonical}, []string{legacy, canonical}},
		{"the new name went out", canonical, []string{}, []string{canonical}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{},
			})
			waitOut(t, database, event, tc.recorded)
			dueNow(t, database, event.ID)
			publisher := &recordingPublisher{}

			holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(t.Context(), unfenced{})

			if sent := topicsOf(publisher.all()); !slices.Equal(sent, tc.sent) {
				t.Errorf("the outbox sent %v, want %v", sent, tc.sent)
			}
			if row := readEventRow(t, database, event.ID); row.publishedAt == nil || !slices.Equal(row.destinations, tc.destinations) {
				t.Errorf("the event has published_at %v and published_destinations %v, want it published to %v", row.publishedAt, row.destinations, tc.destinations)
			}
		})
	}
}
