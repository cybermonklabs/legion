package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCountEnvelopePreservesPublisherValidationAndRouting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind, slug string
		payload         any
		document        bool
		record          *recordIssue
		at              time.Time
		invalid         bool
	}{
		{name: "body", kind: "comment.created", payload: map[string]any{"body": strings.Repeat("界", 1635)}},
		{name: "reply precedence", kind: "comment.created", payload: map[string]any{"reply_to": "thread", "ask_id": "ask"}},
		{name: "blank reply", kind: "comment.created", payload: map[string]any{"reply_to": " "}, invalid: true},
		{name: "blank ask overrides reply", kind: "comment.created", payload: map[string]any{"reply_to": "thread", "ask_id": " "}, invalid: true},
		{name: "invalid urgency", kind: "ask.created", payload: map[string]any{"urgency": "urgent"}, invalid: true},
		{name: "scalar payload", kind: "comment.created", payload: "value"},
		{name: "typed comment payload", kind: "comment.created", payload: model.CommentEventPayload{Comment: model.Comment{Body: "typed detail"}}},
		{name: "answered ask", kind: "ask.answered", payload: map[string]any{"id": "ask"}},
		{name: "answered message", kind: "message.answered", payload: map[string]any{"in_reply_to": "original"}},
		{name: "array payload", kind: "comment.created", payload: []any{1.0, "value"}},
		{name: "null payload", kind: "comment.created"},
		{name: "missing slug", kind: "artifact.version", document: true, invalid: true},
		{name: "document", kind: "artifact.version", document: true, slug: "spec", payload: map[string]any{"body": "retained"}},
		{name: "valid record", kind: "plan.recorded", record: &recordIssue{key: "T-1", project: "T"}, payload: map[string]any{"generation": 1.0, "source": "spec"}},
		{name: "invalid record", kind: "comment.created", record: &recordIssue{key: "T-1", project: "T"}, invalid: true},
		{name: "zero timestamp", kind: "comment.created", at: time.UnixMilli(0), invalid: true},
		{name: "unencodable timestamp", kind: "comment.created", at: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), invalid: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			at := row.at
			if at.IsZero() {
				at = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			}
			event := model.Event{ID: 42, IssueKey: new("T-1"), Project: "T", Type: row.kind,
				Actor: model.Actor{Kind: "session", ID: "ses_writer"}, CreatedAt: at, Payload: row.payload}
			if row.document {
				event.IssueKey, event.ArtifactID = nil, new("00000000-0000-0000-0000-000000000001")
			}
			full, fullErr := envelope(event, row.slug, row.record)
			if fullErr == nil {
				fullErr = full.Validate()
			}
			counted, countErr := countEnvelope(event, row.slug, row.record)
			if countErr == nil {
				countErr = counted.Validate()
			}
			if (fullErr != nil) != row.invalid || (countErr != nil) != row.invalid {
				t.Fatalf("publisher error %v, count error %v, want invalid=%v", fullErr, countErr, row.invalid)
			}
			if row.invalid {
				return
			}
			full.Payload, full.PayloadSummary = "", ""
			counted.Payload, counted.PayloadSummary = "", ""
			if !reflect.DeepEqual(full, counted) {
				t.Fatalf("routing metadata differs: publisher %+v, count %+v", full, counted)
			}
		})
	}
}

func TestOnlyTheCountReadProjectsStoredBodies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:s1"))
	body := strings.Repeat("界", 347657)
	const messageID = "00000000-0000-4000-8000-000000000001"
	const originalID = "00000000-0000-4000-8000-000000000002"
	written := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: backlogAlice,
		Payload: map[string]any{"body": body, "id": messageID, "in_reply_to": originalID, "thread_logins": []string{"private"}},
	})
	if err := readOwed(t.Context(), Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		reader.counting = true
		if err := reader.open(ctx); err != nil {
			return err
		}
		rows, err := reader.fetch(ctx, owedReadPage)
		if err != nil {
			return err
		}
		if len(rows) != 1 || payloadString(rows[0].event.Payload, "body") != "" || payloadString(rows[0].event.Payload, "in_reply_to") != originalID {
			t.Fatalf("count projection changed routing or retained body: %+v", rows)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(t.Context(), eventRowsSQL(`(
		select id, created_at, true as due, next_attempt_at, array[id] as candidates, 1 as window_size
		from events where id = $2
	)`, "$1"), model.RecordEventTypes, written.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("publisher row absent: %v", rows.Err())
	}
	stored, scanned := scanEvent(rows)
	rows.Close()
	if !scanned || stored.failure != nil {
		t.Fatalf("publisher scan: %v", stored.failure)
	}
	item, err := envelope(stored.event, stored.slug, stored.record)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Payload map[string]any `json:"payload"`
		Quiet   bool           `json:"quiet"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Payload["body"] != body || payload.Payload["thread_logins"] != nil || item.InReplyTo != originalID {
		t.Fatal("publisher lost its stored body, topic sanitization or reply correlation")
	}
	if payload.Quiet != events.Quiet(written) || item.PayloadSummary != "T-1 message created: "+strings.Repeat("界", 139) {
		t.Fatalf("publisher changed its quiet flag or full-body summary: quiet=%v summary=%q", payload.Quiet, item.PayloadSummary)
	}
	requireUnsent(t, Deps{Store: database}, "with a maximum stored body", map[string]int64{sendOwnerTopic: 1, sendSession: 1})
	requireOldestOwed(t, Deps{Store: database}, "with a maximum stored body", &Owed{
		EventID: written.ID, Owner: "T-1", Since: written.CreatedAt,
		Destinations: []OwedDestination{{Kind: sendOwnerTopic, Key: model.OwedTopicFamily}, {Kind: sendSession, Key: contracts.LegacyAgentSubject("s1")}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, events.NewBroker())
	defer stop()
	waitFor(t, "the maximum-body event publication", func() bool { return publishedAt(t, database, written.ID) != nil })
	if items := publisher.all(); len(items) == 0 {
		t.Fatal("the publisher sent no maximum-body envelope")
	} else {
		for _, published := range items {
			if published.Payload != item.Payload || published.PayloadSummary != item.PayloadSummary || published.InReplyTo != originalID {
				t.Fatal("the publisher changed the full envelope after the count read")
			}
		}
	}
}

func TestCountProjectionKeepsNonObjectAndMalformedPayloadFailures(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	for index, payload := range []string{`null`, `[1,"x"]`, `"scalar"`, `{"body":"large","unknown":1e1000}`} {
		if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('T-1', $1, 'comment.created', '{"kind":"user","id":"alice"}', $2::jsonb, true)`, index+1, payload); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), "update issues set last_seq = 4 where key = 'T-1'"); err != nil {
		t.Fatal(err)
	}
	requireUnsent(t, Deps{Store: database}, "with original non-object and overflowing payloads", map[string]int64{sendOwnerTopic: 3, "other": 1})
}
