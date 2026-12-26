package outbox

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestIssueSubjectsPublishTheSameStoredEventToBothFilters(t *testing.T) {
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
	if got := storedCopies(t, client, "notifications.dispatch.issue.>"); got != 7 {
		t.Fatalf("the stream holds %d issue copies, want two each for the three issue events and one for the orphan", got)
	}

	type delivery struct {
		subject string
		id      int64
	}
	for _, tc := range []struct {
		name, filter string
		want         []delivery
	}{
		{"legacy", "notifications.dispatch.issue.T-1.>", []delivery{
			{"notifications.dispatch.issue.T-1.issue.updated", issue.ID},
			{"notifications.dispatch.issue.T-1.artifact.version", document.ID},
		}},
		{"project-keyed", "notifications.dispatch.issue.TT.>", []delivery{
			{"notifications.dispatch.issue.TT.T-1.issue.updated", issue.ID},
			{"notifications.dispatch.issue.TT.T-1.artifact.version", document.ID},
		}},
		{"other-project", "notifications.dispatch.issue.QQ.>", []delivery{{"notifications.dispatch.issue.QQ.Q-1.issue.updated", other.ID}}},
		{"other-legacy", "notifications.dispatch.issue.Q-1.>", []delivery{{"notifications.dispatch.issue.Q-1.issue.updated", other.ID}}},
		{"project", "notifications.dispatch.project.TT.>", []delivery{{"notifications.dispatch.project.TT.project.updated", project.ID}}},
		{"unlinked-document", "notifications.dispatch.document.TT.>", []delivery{{"notifications.dispatch.document.TT.notes.artifact.version", projectDoc.ID}}},
		{"orphan-legacy", "notifications.dispatch.issue.ORPH-1.>", []delivery{{"notifications.dispatch.issue.ORPH-1.issue.updated", orphanID}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js := client.JS()
			consumer, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
				Durable: tc.name, FilterSubject: tc.filter, AckPolicy: natsgo.AckExplicitPolicy,
			})
			if err != nil {
				t.Fatalf("create a consumer for %s: %v", tc.filter, err)
			}
			if consumer.NumPending != uint64(len(tc.want)) {
				t.Fatalf("%s has %d pending messages, want exactly %d", tc.filter, consumer.NumPending, len(tc.want))
			}
			sub, err := js.PullSubscribe(tc.filter, tc.name, natsgo.Bind(bus.Stream, tc.name))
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
			Payload: map[string]any{"project": "QQ", "project_key": "QQ"},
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

type streamCopy struct {
	subject string
	payload map[string]json.RawMessage
}

// streamCopies fetches the count messages the stream holds on filter, in stream order, failing
// unless it holds exactly that many, with the event payload each envelope carries.
func streamCopies(t *testing.T, client *bus.Client, durable, filter string, count int) []streamCopy {
	t.Helper()
	ctx := testwait.Context(t)
	js := client.JS()
	consumer, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: durable, FilterSubject: filter, AckPolicy: natsgo.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("create a consumer for %s: %v", filter, err)
	}
	if consumer.NumPending != uint64(count) {
		t.Fatalf("%s has %d pending messages, want exactly %d", filter, consumer.NumPending, count)
	}
	sub, err := js.PullSubscribe(filter, durable, natsgo.Bind(bus.Stream, durable))
	if err != nil {
		t.Fatalf("bind to %s: %v", filter, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	messages, err := sub.Fetch(count, natsgo.Context(ctx))
	if err != nil || len(messages) != count {
		t.Fatalf("%s fetched %d messages, want %d: %v", filter, len(messages), count, err)
	}
	copies := make([]streamCopy, 0, count)
	for _, msg := range messages {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode %s: %v", msg.Subject, err)
		}
		var carried struct {
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &carried); err != nil {
			t.Fatalf("decode the event %s carries: %v", msg.Subject, err)
		}
		copies = append(copies, streamCopy{subject: msg.Subject, payload: carried.Payload})
	}
	return copies
}

func TestTheDaemonsIssueSubjectsCarryNoDocumentDiffAndTheRoutedSessionKeepsIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	person := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, database, "T-1", new("session:session-architect"))
	spec := seedDocument(t, database, new("T-1"), "spec", person)
	const versionDiff, editDiff = "@@ -1 +1 @@\n-Old text.\n+New text.\n", "@@ -1 +1 @@\n-New text.\n+Newer text.\n"
	appendEvents(t, database, broker,
		model.Event{IssueKey: new("T-1"), Type: "artifact.version", Actor: person, Notify: true, Payload: map[string]any{
			"artifact_id": spec, "name": "spec.md", "version": map[string]any{"number": 2, "named": true, "summary": "Second"}, "diff": versionDiff}},
		model.Event{IssueKey: new("T-1"), Type: "artifact.human_edited", Actor: person, Notify: true, Payload: map[string]any{
			"artifact_id": spec, "name": "spec.md", "from_version": 2, "to_version": 3, "editors": []string{"alice"},
			"diff": editDiff, "diff_truncated": false}},
	)
	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})

	heard := map[string]map[string]json.RawMessage{}
	for _, copied := range streamCopies(t, client, "daemon", "notifications.dispatch.issue.>", 4) {
		heard[copied.subject] = copied.payload
	}
	for _, subject := range []string{
		contracts.LegacyDispatchIssueSubject("T-1", "artifact.version"), contracts.DispatchIssueSubject("TT", "T-1", "artifact.version"),
		contracts.LegacyDispatchIssueSubject("T-1", "artifact.human_edited"), contracts.DispatchIssueSubject("TT", "T-1", "artifact.human_edited"),
	} {
		payload, held := heard[subject]
		if !held {
			t.Fatalf("the daemon's filter heard no %s: %v", subject, slices.Sorted(maps.Keys(heard)))
		}
		if diff, carried := payload["diff"]; carried {
			t.Errorf("%s, which the daemon's filter notifications.dispatch.issue.> hears, carries the document's diff %s", subject, diff)
		}
		if string(payload["artifact_id"]) != `"`+spec+`"` || string(payload["name"]) != `"spec.md"` {
			t.Errorf("%s carries %v, want the document's artifact_id and name still", subject, payload)
		}
	}
	var version struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(heard[contracts.DispatchIssueSubject("TT", "T-1", "artifact.version")]["version"], &version); err != nil || version.Number != 2 {
		t.Errorf("the daemon's artifact.version carries version %+v (%v), want the number 2 it decodes", version, err)
	}

	var diffs []string
	for _, copied := range streamCopies(t, client, "routed", contracts.LegacyAgentSubject("session-architect"), 2) {
		var diff string
		if err := json.Unmarshal(copied.payload["diff"], &diff); err != nil {
			t.Fatalf("the routed session's copy on %s carries no diff it can read (%v): %v", copied.subject, err, copied.payload)
		}
		diffs = append(diffs, diff)
	}
	if !slices.Equal(diffs, []string{versionDiff, editDiff}) {
		t.Errorf("the routed session's copies carry the diffs %q, want each event's own", diffs)
	}
}
