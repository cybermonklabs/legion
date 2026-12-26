package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestSystemMessageRetryRepairsCopiedEventsWithoutDroppingPriorProtection(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, "owner@example.com", "alice@example.com", "bob@example.com", "carol@example.com")
	issue := createTestIssue(t, handler, "NOTICE", "Undelivered source privacy")
	for _, project := range []string{"SOURCE", "PRIOR"} {
		seedExec(t, database, project, `insert into projects (key, name, default_assignee, visibility, owner)
			values ($1, $1, 'owner@example.com', 'private', 'owner@example.com')`, project)
	}
	for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com"} {
		seedMember(t, database, deps, login, "restricted", "NOTICE")
	}
	for _, grant := range []struct{ login, project string }{
		{"alice@example.com", "SOURCE"}, {"alice@example.com", "PRIOR"}, {"bob@example.com", "PRIOR"}, {"carol@example.com", "SOURCE"},
	} {
		seedMember(t, database, deps, grant.login, "restricted", grant.project)
	}
	var source string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages (author, target, body)
		values ('{"kind":"session","id":"source-writer","project":"SOURCE"}', 'session:source-recipient', 'Source work') returning id::text`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, type, actor, payload, notify, seq)
		values ($1, 'message.created', '{"kind":"user","id":"alice@example.com"}', jsonb_build_object('id', $2::text), false,
			(select coalesce(max(seq), 0) + 1 from events where issue_key = $1))
		returning id`, issue, source).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	const role = "legacy-notice"
	seedExec(t, database, "the pending source note", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, item_ref, window_opened_at)
		values ($1, $2, $3, 'message.created', 1, 'expired', 'dispatch://' || $3 || '/message/' || $4, now() - interval '2 hours')`,
		eventID, role, issue, source)
	var secondEventID int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, type, actor, payload, notify, seq)
		values ($1, 'message.edited', '{"kind":"user","id":"alice@example.com"}', jsonb_build_object('id', $2::text), false,
			(select coalesce(max(seq), 0) + 1 from events where issue_key = $1))
		returning id`, issue, source).Scan(&secondEventID); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "the second source note", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, $2, $3, 'message.edited', 1, 'expired', now() - interval '2 hours')`, secondEventID, role, issue)
	message := model.SystemMessage{
		ID: uuid.NewString(), IssueKey: issue, Body: "An undelivered event is waiting.",
		UndeliveredRole: role, UndeliveredEventIDs: []int64{secondEventID, eventID},
	}
	actor := model.Actor{Kind: "system", ID: "outbox"}
	seedExec(t, database, "the earlier build's source-less message", `insert into messages
		(id, issue_key, author, body, copied_project_keys, copied_owner_required, copied_parties)
		values ($1, $2, '{"kind":"system","id":"outbox"}', $3, '{PRIOR}', false, '{}')`,
		message.ID, issue, message.Body)
	seedExec(t, database, "the earlier build's already-copied event", `insert into events (issue_key, type, actor, payload, notify, seq)
		values ($1, 'message.created', '{"kind":"system","id":"outbox"}', jsonb_build_object('id', $2::text, 'body', $3::text), false,
			(select coalesce(max(seq), 0) + 1 from events where issue_key = $1))`,
		issue, message.ID, message.Body)
	seedExec(t, database, "the earlier build's undelivered record", `insert into events
		(issue_key, type, actor, payload, notify, seq, copied_project_keys, copied_owner_required, copied_parties)
		values ($1, 'role.undelivered', '{"kind":"system","id":"outbox"}',
			jsonb_build_object('event_id', $2::bigint, 'role', $3::text), false,
			(select coalesce(max(seq), 0) + 1 from events where issue_key = $1), '{PRIOR}', false, '{}')`,
		issue, eventID, role)
	for _, login := range []string{"alice@example.com", "bob@example.com"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/messages/"+message.ID, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("legacy positive control for %s: %d %s", login, response.Code, response.Body)
		}
	}
	for attempt := range 2 {
		if attempt == 1 {
			message.UndeliveredEventIDs = []int64{eventID, secondEventID}
		}
		id, err := served.background().PostSystemMessage(t.Context(), actor, message)
		if err != nil || id != message.ID {
			t.Fatalf("repair attempt %d returned %q, %v", attempt, id, err)
		}
		for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com"} {
			want := 0
			status := http.StatusNotFound
			if login == "alice@example.com" {
				want, status = 1, http.StatusOK
			}
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/messages?limit=1", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s reads the destination: %d %s", login, response.Code, response.Body)
			}
			page := decodeBody[page[messageThreadV2]](t, response)
			if page.Total != want || len(page.Items) != want {
				t.Fatalf("%s reads %d messages, %d items, want %d", login, page.Total, len(page.Items), want)
			}
			response = dispatchRequest(t, handler, http.MethodGet, "/api/v2/messages/"+message.ID, nil, login)
			if response.Code != status {
				t.Fatalf("%s reads repaired message: %d %s, want %d", login, response.Code, response.Body, status)
			}
			seen := []string{"NOTICE", "PRIOR"}
			if login == "alice@example.com" {
				seen = append(seen, "SOURCE")
			} else if login == "carol@example.com" {
				seen = []string{"NOTICE", "SOURCE"}
			}
			ctx := store.WithViewer(t.Context(), store.Viewer{Person: login, Sees: seen})
			var count int
			if err := served.deps.Store.Pool.QueryRow(ctx, `select count(*) from events
				where type = 'message.created' and payload ->> 'id' = $1`, message.ID).Scan(&count); err != nil || count != want {
				t.Fatalf("%s reads %d copied notice events (%v), want %d", login, count, err, want)
			}
			if err := served.deps.Store.Pool.QueryRow(ctx, `select count(*) from events
				where type = 'role.undelivered' and payload ->> 'event_id' = $1`, fmt.Sprint(eventID)).Scan(&count); err != nil || count != want {
				t.Fatalf("%s reads %d undelivered records (%v), want %d", login, count, err, want)
			}
		}
	}
	var pending int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from outbox_role_undelivered_notes
		where event_id = $1 and role = $2 and posted_at is null and message_id is null`, eventID, role).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("API repair changed the outbox's pending state: %d, %v", pending, err)
	}
	message.UndeliveredEventIDs = []int64{eventID, eventID + 1000000}
	if _, err := served.background().PostSystemMessage(t.Context(), actor, message); err == nil {
		t.Fatal("existing-id retry accepted an incomplete source identity")
	}
}

func TestSystemMessageRefusesIncompleteUndeliveredSources(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice@example.com")
	issue := createTestIssue(t, handler, "REFUSE", "Source identity refusal")
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, type, actor, payload, notify, seq)
		values ($1, 'issue.updated', '{"kind":"user","id":"alice@example.com"}', '{}', false,
			(select coalesce(max(seq), 0) + 1 from events where issue_key = $1)) returning id`, issue).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "a note for another role", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'actual-role', $2, 'issue.updated', 1, 'expired', now())`, eventID, issue)
	otherIssue := createTestIssue(t, handler, "OTHER", "Another destination")
	for _, test := range []struct {
		name string
		role string
		ids  []int64
	}{
		{"role-without-events", "actual-role", nil},
		{"events-without-role", "", []int64{eventID}},
		{"wrong-role", "other-role", []int64{eventID}},
		{"missing-event", "actual-role", []int64{eventID, eventID + 1000000}},
		{"repeated-event", "actual-role", []int64{eventID, eventID}},
		{"zero-event", "actual-role", []int64{0}},
		{"negative-event", "actual-role", []int64{-1}},
		{"wrong-destination", "actual-role", []int64{eventID}},
	} {
		t.Run(test.name, func(t *testing.T) {
			destination := issue
			if test.name == "wrong-destination" {
				destination = otherIssue
			}
			message := model.SystemMessage{ID: uuid.NewString(), IssueKey: destination, Body: "Do not publish an incomplete window.",
				UndeliveredRole: test.role, UndeliveredEventIDs: slices.Clone(test.ids)}
			if _, err := served.background().PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "outbox"}, message); err == nil {
				t.Fatal("accepted an incomplete source identity")
			}
			var count int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from messages where id = $1`, message.ID).Scan(&count); err != nil || count != 0 {
				t.Fatalf("refused source identity stored %d messages (%v)", count, err)
			}
		})
	}
}

func TestSystemMessageCopiesOwnerPartiesAndAuthorOnlyReader(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com")
	issue := createTestIssue(t, handler, "PARTY", "Private source parties")
	for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com"} {
		seedMember(t, database, deps, login, "restricted", "PARTY")
	}
	seedExec(t, database, "the source-only author restriction", `insert into comments
		(id, issue_key, author, body, reader_person)
		values ('10000000-0000-4000-8000-000000000001', $1, '{"kind":"user","id":"alice@example.com"}', 'Author-only source', 'alice@example.com')`, issue)
	for _, test := range []struct {
		name, sourceSQL string
	}{
		{"parties", `insert into messages (author, target, body)
			values ('{"kind":"user","id":"alice@example.com"}', 'person:bob@example.com', 'Party source') returning id::text`},
		{"reader", `select '10000000-0000-4000-8000-000000000001'::text`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var source string
			if err := database.Pool.QueryRow(t.Context(), test.sourceSQL).Scan(&source); err != nil {
				t.Fatal(err)
			}
			eventType := "message.created"
			if test.name == "reader" {
				eventType = "comment.created"
			}
			var eventID int64
			if err := database.Pool.QueryRow(t.Context(), `
				with numbered as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
				insert into events (issue_key, type, actor, payload, notify, seq)
				select $1, $2, '{"kind":"user","id":"alice@example.com"}', jsonb_build_object('id', $3::text), false, last_seq
				from numbered returning id`, issue, eventType, source).Scan(&eventID); err != nil {
				t.Fatal(err)
			}
			role := "source-" + test.name
			seedExec(t, database, "the source note", `insert into outbox_role_undelivered_notes
				(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
				values ($1, $2, $3, $4, 1, 'expired', now())`, eventID, role, issue, eventType)
			message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "An undelivered source.",
				UndeliveredRole: role, UndeliveredEventIDs: []int64{eventID}}
			if test.name == "parties" {
				seedExec(t, database, "the earlier build's required parties", `insert into messages
					(id, issue_key, author, body, copied_project_keys, copied_owner_required, copied_parties)
					values ($1, $2, '{"kind":"system","id":"outbox"}', $3, '{}', true, '{person:alice@example.com,person:carol@example.com}')`,
					message.ID, issue, message.Body)
			}
			if _, err := served.background().PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "outbox"}, message); err != nil {
				t.Fatal(err)
			}
			for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com"} {
				wantStatus := http.StatusNotFound
				if login == "alice@example.com" {
					wantStatus = http.StatusOK
				}
				response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/messages/"+message.ID, nil, login)
				if response.Code != wantStatus {
					t.Fatalf("%s reads the %s-protected message: %d %s, want %d", login, test.name, response.Code, response.Body, wantStatus)
				}
				ctx := store.WithViewer(t.Context(), store.Viewer{Person: login, Sees: []string{"PARTY"}})
				for _, relation := range []string{"events", "outbox_role_undelivered_notes"} {
					query := "select count(*) from " + relation + " where event_id = $1"
					if relation == "events" {
						query = "select count(*) from events where id = $1"
					}
					var count int
					want := 0
					if login == "alice@example.com" || test.name == "parties" && login == "bob@example.com" {
						want = 1
					}
					if err := served.deps.Store.Pool.QueryRow(ctx, query, eventID).Scan(&count); err != nil || count != want {
						t.Fatalf("%s reads %d %s rows with %s protection (%v), want %d", login, count, relation, test.name, err, want)
					}
				}
			}
		})
	}
}
