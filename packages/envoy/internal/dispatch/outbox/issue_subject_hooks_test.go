//go:build testhooks

package outbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestAnIssueEventIsStoredOnceUnderItsProjectsName(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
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
	const accessSubject = "notifications.dispatch.project.TT.project.access_changed"
	if visibility.ProjectKey == nil || *visibility.ProjectKey != "TT" {
		t.Fatalf("SetVisibility did not append the event to TT: %+v", visibility)
	}
	visibility.Project = *visibility.ProjectKey
	if _, subjects, err := Envelope(visibility, ""); err != nil || !slices.Equal(subjects, []string{accessSubject}) {
		t.Fatalf("SetVisibility owner subjects = %q, %v; want only %s", subjects, err, accessSubject)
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
	if got := storedCopies(t, client, "notifications.dispatch.issue.>"); got != 3 {
		t.Fatalf("the stream holds %d issue copies, want one for each of the three issue events whose issue has a project", got)
	}
	if row := readEventRow(t, database, orphanID); row.publishedAt != nil || row.attempts != 1 || len(row.destinations) != 0 {
		t.Fatalf("the issue event with no project = %+v, want it backed off with nothing sent", row)
	}
	if _, failure, _ := eventState(t, database, orphanID); failure == nil || !strings.Contains(*failure, "requires a project") {
		t.Fatalf("the issue event with no project failed with %q, want the missing project named", publishFailure(failure))
	}

	type delivery struct {
		subject string
		id      int64
	}
	for _, tc := range []struct {
		name, filter string
		want         []delivery
	}{
		{"project-keyed", "notifications.dispatch.issue.TT.>", []delivery{
			{"notifications.dispatch.issue.TT.T-1.issue.updated", issue.ID},
			{"notifications.dispatch.issue.TT.T-1.artifact.version", document.ID},
		}},
		{"other-project", "notifications.dispatch.issue.QQ.>", []delivery{{"notifications.dispatch.issue.QQ.Q-1.issue.updated", other.ID}}},
		{"project", "notifications.dispatch.project.TT.>", []delivery{
			{"notifications.dispatch.project.TT.project.updated", project.ID},
			{accessSubject, visibility.ID},
		}},
		{"unlinked-document", "notifications.dispatch.document.TT.>", []delivery{{"notifications.dispatch.document.TT.notes.artifact.version", projectDoc.ID}}},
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
				if got, want := msg.Header.Get(natsgo.MsgIdHdr), wantID+":"+want.subject; got != want {
					t.Fatalf("%s is stored under the message id %q, want %q", msg.Subject, got, want)
				}
				if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
					t.Fatalf("acknowledge %s on %s: %v", wantID, tc.filter, err)
				}
			}
		})
	}
}
