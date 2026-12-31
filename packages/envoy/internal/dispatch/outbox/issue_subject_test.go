package outbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestIssueSubjectsPublishTheSameStoredEventToBothFilters(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.dispatch.>", "private.TT.notifications.dispatch.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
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
		Payload: model.IssueEventPayload{Issue: model.Issue{Project: "QQ"}},
	})
	document := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "artifact.version", Actor: actor,
		Payload: model.ArtifactVersionEventPayload{ArtifactID: linked},
	})
	other := appendEvent(t, database, broker, model.Event{
		IssueKey: new("Q-1"), Type: "issue.updated", Actor: actor,
		Payload: model.IssueEventPayload{Issue: model.Issue{Project: "TT"}},
	})
	project := appendEvent(t, database, broker, model.Event{
		ProjectKey: new("TT"), Type: "project.updated", Actor: actor, Payload: model.ProjectUpdatedEventPayload{},
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, visibility, err := access.SetVisibility(ctx, tx, broker, "TT", model.ProjectPrivate, actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	const publicAccess = "notifications.dispatch.project.TT.project.access_changed"
	if visibility.ProjectKey == nil || *visibility.ProjectKey != "TT" {
		t.Fatalf("SetVisibility did not append the event to TT: %+v", visibility)
	}
	visibility.Project = *visibility.ProjectKey
	if _, subjects, err := Envelope(visibility, ""); err != nil || !slices.Equal(subjects, []string{publicAccess}) {
		t.Fatalf("SetVisibility owner subjects = %q, %v; want only %s", subjects, err, publicAccess)
	}
	projectDoc := appendEvent(t, database, broker, model.Event{
		ArtifactID: &unlinked, Type: "artifact.version", Actor: actor, Payload: model.ArtifactVersionEventPayload{ArtifactID: unlinked},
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
	if got := storedCopies(t, client, "notifications.dispatch.issue.>"); got != 2 {
		t.Fatalf("the public issue family holds %d copies, want only the other public project's pair", got)
	}
	if got := storedCopies(t, client, "private.TT.notifications.dispatch.issue.>"); got != 2 {
		t.Fatalf("the private issue family holds %d copies, want one of each private issue event", got)
	}
	for _, family := range []string{"notifications.dispatch.project.>", "notifications.dispatch.document.>"} {
		if got := storedCopies(t, client, family); got != 0 {
			t.Fatalf("%s holds %d copies, want none of a private project's events", family, got)
		}
	}
	if row := readEventRow(t, database, orphanID); row.publishedAt != nil || row.attempts != 0 || row.nextAttempt == nil || len(row.destinations) != 0 {
		t.Fatalf("an orphan with no stored project is left as %+v, want it waiting with no attempt counted", row)
	}

	type delivery struct {
		subject string
		id      int64
	}
	for _, tc := range []struct {
		name, filter string
		want         []delivery
	}{
		{"project-keyed", "private.TT.notifications.dispatch.issue.TT.>", []delivery{
			{"private.TT.notifications.dispatch.issue.TT.T-1.issue.updated", issue.ID},
			{"private.TT.notifications.dispatch.issue.TT.T-1.artifact.version", document.ID},
		}},
		{"other-project", "notifications.dispatch.issue.QQ.>", []delivery{{"notifications.dispatch.issue.QQ.Q-1.issue.updated", other.ID}}},
		{"other-legacy", "notifications.dispatch.issue.Q-1.>", []delivery{{"notifications.dispatch.issue.Q-1.issue.updated", other.ID}}},
		{"project", "private.TT.notifications.dispatch.project.TT.>", []delivery{
			{"private.TT.notifications.dispatch.project.TT.project.updated", project.ID},
			{"private.TT." + publicAccess, visibility.ID},
		}},
		{"unlinked-document", "private.TT.notifications.dispatch.document.TT.>", []delivery{
			{"private.TT.notifications.dispatch.document.TT.notes.artifact.version", projectDoc.ID},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js := client.JS()
			consumer, err := js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
				Durable: tc.name, FilterSubject: tc.filter, AckPolicy: natsgo.AckExplicitPolicy,
			})
			if err != nil {
				t.Fatalf("create a consumer for %s: %v", tc.filter, err)
			}
			if consumer.NumPending != uint64(len(tc.want)) {
				t.Fatalf("%s has %d pending messages, want exactly %d", tc.filter, consumer.NumPending, len(tc.want))
			}
			sub, err := js.PullSubscribe(tc.filter, tc.name, natsgo.Bind(testnatsstream.NotificationsStream, tc.name))
			if err != nil {
				t.Fatalf("bind to %s: %v", tc.filter, err)
			}
			t.Cleanup(func() {
				if err := sub.Unsubscribe(); err != nil {
					t.Errorf("unsubscribe from %s: %v", tc.filter, err)
				}
			})
			messages, err := sub.Fetch(len(tc.want), natsgo.Context(ctx))
			if err != nil || len(messages) != len(tc.want) {
				t.Fatalf("%s fetched %d messages, want %d: %v", tc.filter, len(messages), len(tc.want), err)
			}
			for index, msg := range messages {
				var item contracts.Envelope
				if err := json.Unmarshal(msg.Data, &item); err != nil {
					t.Fatalf("decode %s: %v", msg.Subject, err)
				}
				want := tc.want[index]
				wantID := fmt.Sprintf("dispatch-%d", want.id)
				if msg.Subject != want.subject || item.Topic != msg.Subject || item.Source != "dispatch" ||
					item.EventID != wantID || item.DedupeKey != wantID || sourceEventID(t, item) != want.id {
					t.Fatalf("message %d on %s: subject %q, envelope %+v; want %s for %s", index, tc.filter, msg.Subject, item, want.subject, wantID)
				}
				if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
					t.Fatalf("acknowledge %s on %s: %v", wantID, tc.filter, err)
				}
			}
		})
	}
}

func TestIssueSubjectsRetryOnlyTheDeniedProjectSubject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	legacy := contracts.LegacyDispatchIssueSubject("T-1", "issue.updated")
	canonical := contracts.DispatchIssueSubject("TT", "T-1", "issue.updated")
	allow := []string{legacy, "_INBOX.>", "$JS.API.>"}
	client, subscriber, grant := grantedNATS(t, allow...)
	oldReceived := subscribe(t, subscriber, legacy)
	newReceived := subscribe(t, subscriber, canonical)
	write := func() model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Project: "QQ"}},
		})
	}
	first, second := write(), write()
	outbox := holding(t, Deps{Store: database, Publisher: client, Broker: broker})
	outbox.scan(ctx, unfenced{})
	if row := readEventRow(t, database, first.ID); !slices.Equal(row.destinations, []string{legacy}) || row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("first attempt = %+v, want the legacy subject recorded and the project subject owed", row)
	}
	if row := readEventRow(t, database, second.ID); len(row.destinations) != 0 || row.publishedAt != nil || row.attempts != 0 {
		t.Fatalf("second event = %+v, want it held behind the first", row)
	}
	grant.Grant(t, append(allow, canonical)...)
	dueNow(t, database, first.ID)
	dueNow(t, database, second.ID)
	outbox.scan(ctx, unfenced{})
	for _, event := range []model.Event{first, second} {
		if row := readEventRow(t, database, event.ID); row.publishedAt == nil || !slices.Equal(row.destinations, []string{legacy, canonical}) {
			t.Fatalf("event %d after retry = %+v, want published once to both subjects", event.ID, row)
		}
	}
	flushSubscriber(t, subscriber)
	for _, received := range []struct {
		subject string
		frames  <-chan *natsgo.Msg
	}{{legacy, oldReceived}, {canonical, newReceived}} {
		if len(received.frames) != 2 {
			t.Fatalf("%s received %d publishes, want one per event, including across the retry", received.subject, len(received.frames))
		}
		for _, event := range []model.Event{first, second} {
			if got := envelopeEventID(t, (<-received.frames).Data); got != event.ID {
				t.Fatalf("%s received event %d, want %d in owner order", received.subject, got, event.ID)
			}
		}
	}
}
