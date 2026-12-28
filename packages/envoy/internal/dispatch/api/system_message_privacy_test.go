package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSystemMessageRetryRepairsCopiedEventsWithoutDroppingPriorProtection(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, "owner@example.com", "alice@example.com", "bob@example.com", "carol@example.com")
	issue := createTestIssue(t, handler, "NOTICE", "Undelivered source privacy")
	ordinary, ordinaryEventID := seedSystemMessageConsumerControl(t, database, issue)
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
		ID: uuid.NewString(), IssueKey: issue, Body: "An undelivered event is waiting. See dispatch://" + issue + ".",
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
	seedSystemMessageConsumerRows(t, database, message)
	for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com"} {
		assertSystemMessageConsumers(t, handler, database, issue, ordinary, ordinaryEventID, []model.SystemMessage{message}, login, login != "carol@example.com")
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
			if login == "alice@example.com" {
				want = 1
			}
			assertSystemMessageConsumers(t, handler, database, issue, ordinary, ordinaryEventID, []model.SystemMessage{message}, login, want == 1)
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
	for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com"} {
		assertSystemMessageConsumers(t, handler, database, issue, ordinary, ordinaryEventID, []model.SystemMessage{message}, login, login == "alice@example.com")
	}
}

func TestSystemMessageRefusesIncompleteUndeliveredSources(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice@example.com")
	issue := createTestIssue(t, handler, "REFUSE", "Source identity refusal")
	ordinary, ordinaryEventID := seedSystemMessageConsumerControl(t, database, issue)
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
			assertSystemMessageConsumers(t, handler, database, issue, ordinary, ordinaryEventID, nil, "alice@example.com", false)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/messages/"+message.ID, nil, "alice@example.com")
			if response.Code != http.StatusNotFound {
				t.Fatalf("refused source identity is readable: %d %s", response.Code, response.Body)
			}
			response = dispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+url.Values{
				"from": {"dispatch://" + destination + "/message/" + message.ID}, "kind": {"mentions"},
			}.Encode(), nil, "alice@example.com")
			if response.Code != http.StatusNotFound {
				t.Fatalf("refused source identity has readable references: %d %s", response.Code, response.Body)
			}
		})
	}
}

<<<<<<< OURS
func TestSystemMessageCopiesOwnerParties(t *testing.T) {
||||||| BASE
func TestSystemMessageCopiesOwnerPartiesAndAuthorOnlyReader(t *testing.T) {
=======
func TestSystemMessageCopiesOwnerAndParties(t *testing.T) {
>>>>>>> THEIRS
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com")
	issue := createTestIssue(t, handler, "PARTY", "Private source parties")
	ordinary, ordinaryEventID := seedSystemMessageConsumerControl(t, database, issue)
	for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com"} {
		seedMember(t, database, deps, login, "restricted", "PARTY")
	}
<<<<<<< OURS
	var source string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages (author, target, body)
		values ('{"kind":"user","id":"alice@example.com"}', 'person:bob@example.com', 'Party source') returning id::text`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `
		with numbered as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, type, actor, payload, notify, seq)
		select $1, 'message.created', '{"kind":"user","id":"alice@example.com"}', jsonb_build_object('id', $2::text), false, last_seq
		from numbered returning id`, issue, source).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	const role = "source-parties"
	seedExec(t, database, "the source note", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, $2, $3, 'message.created', 1, 'expired', now())`, eventID, role, issue)
	message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "An undelivered source. See dispatch://" + issue + ".",
		UndeliveredRole: role, UndeliveredEventIDs: []int64{eventID}}
	seedExec(t, database, "the earlier build's required parties", `insert into messages
			(id, issue_key, author, body, copied_project_keys, copied_owner_required, copied_parties)
			values ($1, $2, '{"kind":"system","id":"outbox"}', $3, '{}', true, '{person:alice@example.com,person:carol@example.com}')`,
		message.ID, issue, message.Body)
	seedExec(t, database, "the earlier build's summary event", `
			with numbered as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
			insert into events (issue_key, type, actor, payload, notify, seq)
			select $1, 'message.created', '{"kind":"system","id":"outbox"}',
				jsonb_build_object('id', $2::text, 'body', $3::text), false, last_seq
			from numbered`, issue, message.ID, message.Body)
	if _, err := served.background().PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "outbox"}, message); err != nil {
		t.Fatal(err)
	}
	seedSystemMessageConsumerRows(t, database, message)
	for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com"} {
		assertSystemMessageConsumers(t, handler, database, issue, ordinary, ordinaryEventID, []model.SystemMessage{message}, login, login == "alice@example.com")
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: login, Sees: []string{"PARTY"}})
		for _, relation := range []string{"events", "outbox_role_undelivered_notes"} {
			query := "select count(*) from " + relation + " where event_id = $1"
			if relation == "events" {
				query = "select count(*) from events where id = $1"
			}
			var count int
			want := 0
			if login == "alice@example.com" || login == "bob@example.com" {
				want = 1
			}
			if err := served.deps.Store.Pool.QueryRow(ctx, query, eventID).Scan(&count); err != nil || count != want {
				t.Fatalf("%s reads %d %s rows (%v), want %d", login, count, relation, err, want)
||||||| BASE
	seedExec(t, database, "the source-only author restriction", `insert into comments
		(id, issue_key, author, body, reader_person)
		values ('10000000-0000-4000-8000-000000000001', $1, '{"kind":"user","id":"alice@example.com"}', 'Author-only source', 'alice@example.com')`, issue)
	var summaries []model.SystemMessage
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
			message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "An undelivered source. See dispatch://" + issue + ".",
				UndeliveredRole: role, UndeliveredEventIDs: []int64{eventID}}
			if test.name == "parties" {
				seedExec(t, database, "the earlier build's required parties", `insert into messages
					(id, issue_key, author, body, copied_project_keys, copied_owner_required, copied_parties)
					values ($1, $2, '{"kind":"system","id":"outbox"}', $3, '{}', true, '{person:alice@example.com,person:carol@example.com}')`,
					message.ID, issue, message.Body)
				seedExec(t, database, "the earlier build's summary event", `
					with numbered as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
					insert into events (issue_key, type, actor, payload, notify, seq)
					select $1, 'message.created', '{"kind":"system","id":"outbox"}',
						jsonb_build_object('id', $2::text, 'body', $3::text), false, last_seq
					from numbered`, issue, message.ID, message.Body)
			}
			if _, err := served.background().PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "outbox"}, message); err != nil {
				t.Fatal(err)
			}
			seedSystemMessageConsumerRows(t, database, message)
			summaries = append(summaries, message)
			for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com"} {
				assertSystemMessageConsumers(t, handler, database, issue, ordinary, ordinaryEventID, summaries, login, login == "alice@example.com")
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
=======
	var source string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages (author, target, body)
		values ('{"kind":"user","id":"alice@example.com"}', 'person:bob@example.com', 'Party source') returning id::text`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `
		with numbered as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, type, actor, payload, notify, seq)
		select $1, 'message.created', '{"kind":"user","id":"alice@example.com"}', jsonb_build_object('id', $2::text), false, last_seq
		from numbered returning id`, issue, source).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	const role = "source-parties"
	seedExec(t, database, "the source note", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, $2, $3, 'message.created', 1, 'expired', now())`, eventID, role, issue)
	message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "An undelivered source. See dispatch://" + issue + ".",
		UndeliveredRole: role, UndeliveredEventIDs: []int64{eventID}}
	seedExec(t, database, "the earlier build's required parties", `insert into messages
		(id, issue_key, author, body, copied_project_keys, copied_owner_required, copied_parties)
		values ($1, $2, '{"kind":"system","id":"outbox"}', $3, '{}', true, '{person:alice@example.com,person:carol@example.com}')`,
		message.ID, issue, message.Body)
	seedExec(t, database, "the earlier build's summary event", `
		with numbered as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, type, actor, payload, notify, seq)
		select $1, 'message.created', '{"kind":"system","id":"outbox"}',
			jsonb_build_object('id', $2::text, 'body', $3::text), false, last_seq
		from numbered`, issue, message.ID, message.Body)
	if _, err := served.background().PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "outbox"}, message); err != nil {
		t.Fatal(err)
	}
	seedSystemMessageConsumerRows(t, database, message)
	for _, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com"} {
		assertSystemMessageConsumers(t, handler, database, issue, ordinary, ordinaryEventID, []model.SystemMessage{message}, login, login == "alice@example.com")
		want := 0
		if login == "alice@example.com" || login == "bob@example.com" {
			want = 1
		}
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: login, Sees: []string{"PARTY"}})
		for relation, query := range map[string]string{
			"events":                        "select count(*) from events where id = $1",
			"outbox_role_undelivered_notes": "select count(*) from outbox_role_undelivered_notes where event_id = $1",
		} {
			var count int
			if err := served.deps.Store.Pool.QueryRow(ctx, query, eventID).Scan(&count); err != nil || count != want {
				t.Fatalf("%s reads %d %s rows (%v), want %d", login, count, relation, err, want)
>>>>>>> THEIRS
			}
		}
	}
}

func seedSystemMessageConsumerControl(t *testing.T, database *store.Store, issue string) (model.Message, int64) {
	t.Helper()
	message := model.Message{ID: uuid.NewString(), Body: "An ordinary same-issue message. See dispatch://" + issue + "."}
	seedExec(t, database, "the ordinary same-issue message", `insert into messages (id, issue_key, author, body)
		values ($1, $2, '{"kind":"user","id":"alice@example.com"}', $3)`, message.ID, issue, message.Body)
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `
		with numbered as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, type, actor, payload, notify, seq)
		select $1, 'message.created', '{"kind":"user","id":"alice@example.com"}',
			jsonb_build_object('id', $2::text, 'body', $3::text), false, last_seq
		from numbered returning id`, issue, message.ID, message.Body).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	seedSystemMessageConsumerRows(t, database, model.SystemMessage{ID: message.ID, IssueKey: issue})
	return message, eventID
}

func seedSystemMessageConsumerRows(t *testing.T, database *store.Store, message model.SystemMessage) {
	t.Helper()
	seedExec(t, database, "the session that the message was delivered to, in the message's project", `insert into agent_sessions
		(id, project_key, placed_by_broker, target_project_keys)
		select 'summary-reader-session', i.project_key, true, array[i.project_key] from issues i where i.key = $1
		on conflict do nothing`, message.IssueKey)
	seedExec(t, database, "the message's recorded delivery", `insert into message_deliveries
		(message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'btw', 'summary-reader-session', 'sent')`, message.ID)
	seedExec(t, database, "the message's issue reference", `insert into refs (from_kind, from_id, to_kind, to_id)
		values ('message', $1, 'issue', $2) on conflict do nothing`, message.ID, message.IssueKey)
}

func assertSystemMessageConsumers(t *testing.T, handler http.Handler, database *store.Store, issue string, ordinary model.Message, ordinaryEventID int64, summaries []model.SystemMessage, login string, visible bool) {
	t.Helper()
	want := map[string]string{ordinary.ID: ordinary.Body}
	if visible {
		for _, summary := range summaries {
			want[summary.ID] = summary.Body
		}
	}
	assertMessage := func(message model.Message) {
		t.Helper()
		body, held := want[message.ID]
		if !held || message.Body != body || len(message.Deliveries) != 1 {
			t.Fatalf("%s reads message %s with body %q and deliveries %+v, want body %q and one recorded delivery", login, message.ID, message.Body, message.Deliveries, body)
		}
		delivery := message.Deliveries[0]
		if delivery.MessageID != message.ID || delivery.Attempt != 1 || delivery.Delivery != "btw" || delivery.SessionID != "summary-reader-session" || delivery.State != "sent" {
			t.Fatalf("%s reads delivery %+v, want %s attempt 1 sent btw to summary-reader-session", login, delivery, message.ID)
		}
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/messages?limit=100", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s lists the destination messages: %d %s", login, response.Code, response.Body)
	}
	listed := decodeBody[page[messageThreadV2]](t, response)
	if listed.Total != len(want) || len(listed.Items) != len(want) {
		t.Fatalf("%s reads %d messages and %d items, want %d", login, listed.Total, len(listed.Items), len(want))
	}
	seen := make(map[string]bool, len(listed.Items))
	for _, item := range listed.Items {
		assertMessage(item.Message)
		if seen[item.ID] {
			t.Fatalf("%s lists message %s twice", login, item.ID)
		}
		seen[item.ID] = true
	}
	ids := []string{ordinary.ID}
	for _, summary := range summaries {
		ids = append(ids, summary.ID)
	}
	for _, id := range ids {
		_, held := want[id]
		status := http.StatusNotFound
		if held {
			status = http.StatusOK
		}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/messages/"+id, nil, login)
		if response.Code != status {
			t.Fatalf("%s reads message %s: %d %s, want %d", login, id, response.Code, response.Body, status)
		}
		if held {
			assertMessage(decodeBody[messageReadV2](t, response).Message)
		}
		response = dispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+url.Values{
			"from": {"dispatch://" + issue + "/message/" + id}, "kind": {"mentions"},
		}.Encode(), nil, login)
		if response.Code != status {
			t.Fatalf("%s reads message %s's references: %d %s, want %d", login, id, response.Code, response.Body, status)
		}
		if held {
			references := decodeBody[referencesV2](t, response)
			if references.Node.Kind != "message" || references.Node.ID != id || references.Total != 1 || len(references.Items) != 1 {
				t.Fatalf("%s reads message %s's references %+v, want its identity and one issue link", login, id, references)
			}
			edge := references.Items[0]
			if edge.Kind != "mentions" || edge.Direction != "out" || edge.Node.Kind != "issue" || edge.Node.ID != issue {
				t.Fatalf("%s reads message %s's reference %+v, want an outgoing issue mention of %s", login, id, edge, issue)
			}
		}
	}
	response = dispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+url.Values{
		"to": {"dispatch://" + issue}, "kind": {"mentions"}, "limit": {"100"},
	}.Encode(), nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads issue backlinks: %d %s", login, response.Code, response.Body)
	}
	references := decodeBody[referencesV2](t, response)
	if references.Total != len(want) || len(references.Items) != len(want) {
		t.Fatalf("%s reads %d issue backlinks and %d items, want %d", login, references.Total, len(references.Items), len(want))
	}
	clear(seen)
	for _, edge := range references.Items {
		id := edge.Node.ID
		if edge.Node.Kind == "block" && edge.Node.Parent != nil && edge.Node.Parent.Kind == "message" {
			id = edge.Node.Parent.ID
			if edge.Node.ID != "message/"+id+"#b1" || edge.Node.BlockID != "b1" {
				t.Fatalf("%s reads unexpected citing block %+v, want message %s's first paragraph", login, edge.Node, id)
			}
		} else if edge.Node.Kind != "message" {
			t.Fatalf("%s reads unexpected citing node %+v, want a message or its first paragraph", login, edge.Node)
		}
		body, held := want[id]
		if !held || seen[id] || edge.Excerpt == nil || edge.Excerpt.Text != body || edge.Kind != "mentions" || edge.Direction != "in" {
			t.Fatalf("%s reads unexpected issue backlink %+v, want exactly message bodies %v", login, edge, want)
		}
		seen[id] = true
	}
	eventIDs := fmt.Sprint(ordinaryEventID)
	wantEvents := map[int64]string{ordinaryEventID: ordinary.ID}
	for _, summary := range summaries {
		var eventID int64
		if err := database.Pool.QueryRow(t.Context(), `select id from events
			where issue_key = $1 and type = 'message.created' and payload ->> 'id' = $2`, issue, summary.ID).Scan(&eventID); err != nil {
			t.Fatalf("read the copied event identity of message %s: %v", summary.ID, err)
		}
		eventIDs += "," + fmt.Sprint(eventID)
		if visible {
			wantEvents[eventID] = summary.ID
		}
	}
	response = dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/events?ids="+eventIDs+"&limit=100", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads the ordinary and copied events: %d %s", login, response.Code, response.Body)
	}
	events := decodeBody[page[model.Event]](t, response)
	if events.Total != len(wantEvents) || len(events.Items) != len(wantEvents) {
		t.Fatalf("%s reads %d events and %d items, want %d", login, events.Total, len(events.Items), len(wantEvents))
	}
	clear(seen)
	for _, event := range events.Items {
		messageID, held := wantEvents[event.ID]
		payload, ok := event.Payload.(map[string]any)
		if !held || seen[messageID] || event.Type != "message.created" || !ok || payload["id"] != messageID || payload["body"] != want[messageID] {
			t.Fatalf("%s reads unexpected event %+v, want event identities %v and message bodies %v", login, event, wantEvents, want)
		}
		seen[messageID] = true
	}
}

func TestSystemMessageConcurrentPostsKeepOneStoredMessage(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "ONCE", "Concurrent system posts")
	other := createTestIssue(t, handler, "ELSE", "Another issue")
	message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "One ordinary system message"}
	actor := model.Actor{Kind: "system", ID: "outbox"}
	type answer struct {
		id  string
		err error
	}
	done := make(chan answer, 2)
	for range 2 {
		go func() {
			id, err := served.background().PostSystemMessage(t.Context(), actor, message)
			done <- answer{id, err}
		}()
	}
	for range 2 {
		result := testwait.Receive(t, "the concurrent system post", done)
		if result.err != nil || result.id != message.ID {
			t.Fatalf("concurrent post returned %q, %v", result.id, result.err)
		}
	}
	for _, query := range []string{
		`select count(*) from messages where id = $1::uuid`,
		`select count(*) from events where type = 'message.created' and payload ->> 'id' = $1`,
	} {
		var count int
		if err := database.Pool.QueryRow(t.Context(), query, message.ID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("concurrent post has count=%d (%v) for %s, want one", count, err, query)
		}
	}
	message.IssueKey = other
	if _, err := served.background().PostSystemMessage(t.Context(), actor, message); err == nil {
		t.Fatal("same-id retry accepted another issue")
	}
}

//nolint:paralleltest // the lock-wait fixture gives every statement a 200 ms role default.
func TestSystemMessageSourceLockWaitsPastTheRolesDefault(t *testing.T) {
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "SOURCEWAIT", "System source lock wait")
	var event int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, type, actor, payload, notify, seq)
		values ($1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false,
			(select coalesce(max(seq), 0) + 1 from events where issue_key = $1)) returning id`, issue).Scan(&event); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "the source lock note", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'waiter', $2, 'issue.updated', 1, 'expired', now())`, event, issue)
	message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, UndeliveredRole: "waiter", UndeliveredEventIDs: []int64{event}}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{{
		Name: "verified source identities",
		Hold: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select event_id from outbox_role_undelivered_notes where event_id = $1 for update`, event)
			return err
		},
		Wait: func(ctx context.Context, tx pgx.Tx) error {
			return validateUndeliveredMessageSources(ctx, tx, message)
		},
	}})
}
