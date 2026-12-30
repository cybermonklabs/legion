package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCountEnvelopePreservesPublisherValidationAndRouting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind, slug string
		payload          any
		document         bool
		record           *recordIssue
		visibility       string
		at               time.Time
		invalid          bool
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
		{name: "valid record", kind: "plan.recorded", record: &recordIssue{key: "T-1", project: "T", visibility: model.ProjectPublic}, payload: map[string]any{"generation": 1.0, "source": "spec"}},
		{name: "private record", kind: "plan.recorded", record: &recordIssue{key: "T-1", project: "T", visibility: model.ProjectPrivate}, payload: map[string]any{"generation": 1.0, "source": "spec"}},
		{name: "record of unknown visibility", kind: "plan.recorded", record: &recordIssue{key: "T-1", project: "T"}, invalid: true},
		{name: "invalid record", kind: "comment.created", record: &recordIssue{key: "T-1", project: "T", visibility: model.ProjectPublic}, invalid: true},
		{name: "private issue", kind: "comment.created", visibility: model.ProjectPrivate, payload: map[string]any{"body": "detail"}},
		{name: "issue of unknown visibility", kind: "comment.created", visibility: "unknown", payload: map[string]any{"body": "detail"}, invalid: true},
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
			visibility := cmp.Or(row.visibility, model.ProjectPublic)
			full, fullErr := scopedEnvelope(event, row.slug, row.record, visibility)
			if fullErr == nil {
				fullErr = full.Validate()
			}
			counted, countErr := scopedCountEnvelope(event, row.slug, row.record, visibility)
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
		from event_delivery where id = $2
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
			want := item.Payload
			if destinationKey(published.Topic) == ownerTopicKey {
				want = stampedFrame(want, access.ProjectPrivacy{})
			}
			if published.Payload != want || published.PayloadSummary != item.PayloadSummary || published.InReplyTo != originalID {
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

func TestCountProjectionPreservesEveryNonStringBody(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	cases := []struct {
		payload, projected string
	}{
		{`{"body":"detail","reply_to":"thread"}`, `{"reply_to":"thread"}`},
		{`{"body":"","value":1}`, `{"value":1}`},
		{`{"body":null}`, `{"body":null}`},
		{`{"body":42}`, `{"body":42}`},
		{`{"body":true}`, `{"body":true}`},
		{`{"body":{"body":"nested"}}`, `{"body":{"body":"nested"}}`},
		{`{"body":["body","nested"]}`, `{"body":["body","nested"]}`},
		{`{"reply_to":"thread"}`, `{"reply_to":"thread"}`},
		{`["body",{"body":"nested"},1]`, `["body",{"body":"nested"},1]`},
		{`null`, `null`},
		{`"body"`, `"body"`},
		{`42`, `42`},
		{`false`, `false`},
	}
	ids := make(map[int64]int, len(cases))
	for index, row := range cases {
		var id int64
		if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('T-1', $1, 'comment.created', '{"kind":"user","id":"alice"}', $2::jsonb, true) returning id`,
			index+1, row.payload).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = index
	}
	if err := readOwed(t.Context(), Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		reader.counting = true
		if err := reader.open(ctx); err != nil {
			return err
		}
		counted, err := reader.fetch(ctx, owedReadPage)
		if err != nil {
			return err
		}
		if len(counted) != len(cases) {
			t.Fatalf("projected %d rows, want %d", len(counted), len(cases))
		}
		seen := make(map[int64]bool, len(counted))
		for _, row := range counted {
			index, found := ids[row.event.ID]
			if !found || seen[row.event.ID] {
				t.Fatalf("unexpected or repeated count event %d", row.event.ID)
			}
			seen[row.event.ID] = true
			var want any
			if err := json.Unmarshal([]byte(cases[index].projected), &want); err != nil {
				t.Fatal(err)
			}
			if row.failure != nil || row.fullCountPayload || !reflect.DeepEqual(row.event.Payload, want) {
				t.Fatalf("payload %s projected as %#v, want %#v; failure=%v fallback=%v",
					cases[index].payload, row.event.Payload, want, row.failure, row.fullCountPayload)
			}
		}
		rows, err := reader.tx.Query(ctx, owedEventsSQL, model.RecordEventTypes)
		if err != nil {
			return err
		}
		defer rows.Close()
		clear(seen)
		for rows.Next() {
			row, scanned := scanEvent(rows)
			index, found := ids[row.event.ID]
			if !found || seen[row.event.ID] {
				t.Fatalf("unexpected or repeated publisher event %d", row.event.ID)
			}
			seen[row.event.ID] = true
			var want any
			if err := json.Unmarshal([]byte(cases[index].payload), &want); err != nil {
				t.Fatal(err)
			}
			if !scanned || row.failure != nil || !reflect.DeepEqual(row.event.Payload, want) {
				t.Fatalf("publisher payload %s became %#v: %v", cases[index].payload, row.event.Payload, row.failure)
			}
		}
		if len(seen) != len(cases) {
			t.Fatalf("publisher read %d rows, want %d", len(seen), len(cases))
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCountProjectionKeepsPublisherOwnerAndRecordRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:s1"))
	document := seedDocument(t, database, new("T-1"), "spec", backlogAlice)
	cases := []struct {
		issue, artifact, project *string
		kind, payload, owner     string
		record                   bool
	}{
		{issue: new("T-1"), kind: "plan.recorded", payload: `{"issue":"missing","body":"detail"}`, owner: "T-1"},
		{artifact: &document, kind: "plan.recorded", payload: `{"issue":"T-1","body":"detail"}`, owner: document},
		{project: new("TT"), kind: "plan.recorded", payload: `{"issue":"T-1","body":"detail"}`, owner: "TT"},
		{kind: "plan.recorded", payload: `{"issue":"T-1","body":"detail","generation":1}`, owner: "T-1", record: true},
		{kind: "plan.recorded", payload: `{"issue":"missing","body":"detail"}`},
		{kind: "comment.created", payload: `{"issue":"T-1","body":"detail"}`},
	}
	ids := make(map[int64]int, len(cases))
	for index, row := range cases {
		var id int64
		if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify)
			values ($1, $2::uuid, $3, $4, $5, '{"kind":"user","id":"alice"}', $6::jsonb, true) returning id`,
			row.issue, row.artifact, row.project, index+1, row.kind, row.payload).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = index
	}
	if err := readOwed(t.Context(), Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		reader.counting = true
		if err := reader.open(ctx); err != nil {
			return err
		}
		counted, err := reader.fetch(ctx, owedReadPage)
		if err != nil {
			return err
		}
		if len(counted) != len(cases) {
			t.Fatalf("count read %d owner rows, want %d", len(counted), len(cases))
		}
		byID := make(map[int64]pendingEvent, len(counted))
		for _, row := range counted {
			index, found := ids[row.event.ID]
			if !found {
				t.Fatalf("unexpected owner event %d", row.event.ID)
			}
			want := cases[index]
			if row.failure != nil || row.ownerName() != want.owner || (row.record != nil) != want.record {
				t.Fatalf("event %d owner=%q record=%+v failure=%v, want owner=%q record=%v",
					row.event.ID, row.ownerName(), row.record, row.failure, want.owner, want.record)
			}
			if want.record && (row.record.key != "T-1" || row.record.project != "TT") {
				t.Fatalf("record lost its issue or project: %+v", row.record)
			}
			byID[row.event.ID] = row.pendingEvent
		}
		rows, err := reader.tx.Query(ctx, owedEventsSQL, model.RecordEventTypes)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			full, scanned := scanEvent(rows)
			projected, found := byID[full.event.ID]
			if !found || !scanned || full.failure != nil {
				t.Fatalf("publisher owner row %d is missing or failed: %v", full.event.ID, full.failure)
			}
			if !full.event.CreatedAt.Equal(projected.event.CreatedAt) {
				t.Fatalf("event %d was created at %v for the publisher and %v for the count", full.event.ID, full.event.CreatedAt, projected.event.CreatedAt)
			}
			full.event.CreatedAt, projected.event.CreatedAt = time.Time{}, time.Time{}
			full.event.Payload, projected.event.Payload = nil, nil
			if !reflect.DeepEqual(full, projected) {
				t.Fatalf("event %d publisher/count row metadata differ:\npublisher=%+v\ncount=%+v", full.event.ID, full, projected)
			}
			delete(byID, full.event.ID)
		}
		if len(byID) != 0 {
			t.Fatalf("publisher missed %d owner rows", len(byID))
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCountProjectionReadsEachStoredBodyOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	const count = 12
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'T-1', n, 'comment.created', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('body', (select string_agg(md5(n::text || ':' || part::text), '' order by part)
		                                  from generate_series(1, 256) part)), true
		from generate_series(1, $1::integer) n`, count); err != nil {
		t.Fatal(err)
	}
	if err := readOwed(t.Context(), Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		var tracking string
		if err := reader.tx.QueryRow(ctx, "show track_counts").Scan(&tracking); err != nil {
			return err
		}
		if tracking != "on" {
			t.Fatalf("TOAST read control requires track_counts=on, got %q", tracking)
		}
		var external int
		if err := reader.tx.QueryRow(ctx, `select count(*) from events where pg_column_toast_chunk_id(payload) is not null`).Scan(&external); err != nil {
			return err
		}
		if external != count {
			t.Fatalf("TOAST read control stored %d external payloads, want %d", external, count)
		}
		reads := func() (int64, error) {
			var scans int64
			err := reader.tx.QueryRow(ctx, `select coalesce(sum(idx_scan), 0)::bigint from pg_stat_xact_all_tables
				where relid = (select reltoastrelid from pg_class where oid = 'events'::regclass)`).Scan(&scans)
			return scans, err
		}
		before, err := reads()
		if err != nil {
			return err
		}
		reader.counting = true
		if err := reader.open(ctx); err != nil {
			return err
		}
		rows, err := reader.fetch(ctx, owedReadPage)
		if err != nil {
			return err
		}
		after, err := reads()
		if err != nil {
			return err
		}
		if len(rows) != count {
			t.Fatalf("TOAST read control fetched %d events, want %d", len(rows), count)
		}
		for _, row := range rows {
			if row.failure != nil || row.fullCountPayload || payloadString(row.event.Payload, "body") != "" {
				t.Fatalf("event %d retained a body or required fallback: failure=%v fallback=%v",
					row.event.ID, row.failure, row.fullCountPayload)
			}
		}
		if fetched := after - before; fetched != count {
			t.Fatalf("the count fetched stored payloads %d times for %d events, want each once", fetched, count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
