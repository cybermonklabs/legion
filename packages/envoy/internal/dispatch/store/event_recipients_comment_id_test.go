package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	recipientsCommentIDVersion     = 20270101061117
	recipientsCommentIDFillVersion = 20270101061119
	recipientsCommentIDName        = "20270101061117_event_recipients_comment_id"
)

const (
	recipientsPerson = `{"kind":"user","id":"alice"}`
	recipientsAgent  = `{"kind":"session","id":"session-writer"}`
)

func appendRecipientsEvent(t *testing.T, store *Store, kind, actor, payload string, createdAt time.Time) int64 {
	t.Helper()
	var id int64
	if err := store.Pool.QueryRow(t.Context(), `
		insert into events (type, actor, payload, notify, created_at, seq)
		values ($1, $2::jsonb, $3::jsonb, false, $4, 0) returning id
	`, kind, actor, payload, createdAt).Scan(&id); err != nil {
		t.Fatalf("append the %s with the payload %s: %v", kind, payload, err)
	}
	return id
}

func writeRecipientRow(t *testing.T, store *Store, event int64, kind, addressee string) {
	t.Helper()
	execFixture(t, t.Context(), store, fmt.Sprintf("write the row of %s %s of event %d", kind, addressee, event), `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select e.id, $2, $3, 'route', 1, `+model.PersonWordsSQL("e")+`, true, e.created_at from events e where e.id = $1
	`, event, kind, addressee)
}

func commentIDsOfRecipients(t *testing.T, store *Store, event int64) map[string]string {
	t.Helper()
	rows, err := store.Pool.Query(t.Context(), `
		select addressee_kind, coalesce(comment_id::text, '') from event_recipients where event_id = $1
	`, event)
	if err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	defer rows.Close()
	ids := map[string]string{}
	for rows.Next() {
		var kind, comment string
		if err := rows.Scan(&kind, &comment); err != nil {
			t.Fatalf("read a row of event %d: %v", event, err)
		}
		ids[kind] = comment
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	return ids
}

func requireCommentID(t *testing.T, store *Store, what string, event int64, kind, want string) {
	t.Helper()
	got, ok := commentIDsOfRecipients(t, store, event)[kind]
	switch {
	case !ok:
		t.Errorf("%s: the event has no row of the kind %s", what, kind)
	case got != want:
		t.Errorf("%s: the row of the %s has the comment_id %q, want %q", what, kind, got, want)
	}
}

func TestEachRecipientRowNamesTheCommentOfItsEvent(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	now := time.Now()
	aboutAComment, aboutNone := 0, 0
	for _, kind := range contracts.DispatchEventTypes {
		id := uuid.NewString()
		named := "id"
		if kind == model.CommentAccepted.Type() || kind == model.CommentWithdrawn.Type() || kind == model.CommentWritten.Type() {
			named = "comment_id"
		}
		payload := `{"` + named + `": "` + id + `"}`
		decoded, _ := model.DecodeEventPayload(kind, []byte(payload))
		want := ""
		if comment, ok := model.DecodedEventPayload(model.Event{Type: kind, Payload: decoded}).(model.CommentEventPayload); ok {
			want = comment.ID
			aboutAComment++
		} else {
			aboutNone++
		}
		event := appendRecipientsEvent(t, store, kind, recipientsAgent, payload, now)
		writeRecipientRow(t, store, event, "session", "session-reader")
		requireCommentID(t, store, kind, event, "session", want)
	}
	if aboutAComment == 0 || aboutNone == 0 {
		t.Fatalf("premise: %d event types are about a comment and %d are not, want some of each", aboutAComment, aboutNone)
	}

	for _, payload := range []string{`{}`, `{"id": 5}`, `{"id": "no"}`} {
		event := appendRecipientsEvent(t, store, "comment.created", recipientsAgent, payload, now)
		writeRecipientRow(t, store, event, "session", "session-reader")
		requireCommentID(t, store, "a comment.created with the payload "+payload, event, "session", "")
	}

	given := uuid.NewString()
	writeGiven := func(event int64, comment *string) {
		t.Helper()
		execFixture(t, t.Context(), store, fmt.Sprintf("write a row of event %d that gives a comment_id", event), `
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, comment_id)
			values ($1, 'session', 'session-reader', 'route', 1, false, true, now(), $2)
		`, event, comment)
	}
	const noEvent, noEventWithID = -1, -2
	writeGiven(noEvent, nil)
	requireCommentID(t, store, "a row with no event", noEvent, "session", "")
	writeGiven(noEventWithID, &given)
	requireCommentID(t, store, "a row with no event whose insert gives a comment_id", noEventWithID, "session", given)
	issue := appendRecipientsEvent(t, store, "issue.updated", recipientsAgent, `{"id": "`+uuid.NewString()+`"}`, now)
	writeGiven(issue, &given)
	requireCommentID(t, store, "a row of an issue.updated whose insert gives a comment_id", issue, "session", "")

	var folded *string
	if err := store.Pool.QueryRow(t.Context(), `select public.event_comment_id('comment.created', '{"id": 5}')::text`).Scan(&folded); err != nil {
		t.Errorf("ask for the comment of a constant payload with no valid id: %v", err)
	} else if folded != nil {
		t.Errorf("a constant payload with no valid id names the comment %s, want none", *folded)
	}
}

func TestTheFillNamesTheCommentOfEachRowThatThePassCanDelete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, recipientsCommentIDVersion-1)
	now := time.Now()
	named := map[string]string{}
	event := func(kind, actor string, addressees ...string) int64 {
		t.Helper()
		comment := uuid.NewString()
		id := appendRecipientsEvent(t, store, kind, actor, `{"id": "`+comment+`"}`, now)
		for _, addressee := range addressees {
			writeRecipientRow(t, store, id, addressee, addressee+"-reader")
		}
		named[kind] = comment
		return id
	}
	created := event("comment.created", recipientsPerson, "session", "role")
	edited := event("comment.edited", recipientsAgent, "session")
	accepted := event("suggestion.accepted", recipientsAgent, "session")
	issue := event("issue.updated", recipientsAgent, "session")

	requireFilled := func(when string) {
		t.Helper()
		requireCommentID(t, store, when+": a person's comment.created", created, "role", named["comment.created"])
		requireCommentID(t, store, when+": a person's comment.created", created, "session", "")
		requireCommentID(t, store, when+": an agent's comment.edited", edited, "session", named["comment.edited"])
		requireCommentID(t, store, when+": an agent's suggestion.accepted", accepted, "session", named["suggestion.accepted"])
		requireCommentID(t, store, when+": an agent's issue.updated", issue, "session", "")
	}
	if err := store.MigrateThrough(ctx, recipientsCommentIDFillVersion); err != nil {
		t.Fatalf("migrate through the fill: %v", err)
	}
	requireFilled("after the fill")

	if err := runDownScript(t, store, recipientsCommentIDName, psqlStops); err != nil {
		t.Fatalf("run the down file: %v", err)
	}
	if err := store.MigrateThrough(ctx, recipientsCommentIDFillVersion); err != nil {
		t.Fatalf("migrate through the fill after the down file: %v", err)
	}
	requireFilled("after the down file and a second fill")
}

const deletionOfTheBuildBeforeSQL = `
	with doomed as (
		select r.event_id, r.addressee_kind, r.addressee
		  from event_recipients r
		  join event_delivery e on e.id = r.event_id
		 where (r.addressee_kind = 'role' or not r.person_words)
		   and r.event_id <= (select id from events where created_at < $1 order by created_at desc, id desc limit 1)
		   and e.published_at is not null and e.created_at < $1
		 limit $2
	)
	delete from event_recipients r using doomed d
	 where r.event_id = d.event_id and r.addressee_kind = d.addressee_kind and r.addressee = d.addressee`

func TestTheDeletionPassOfTheBuildBeforeKeepsEachRowOfAComment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	old := time.Now().Add(-48 * time.Hour)
	event := func(kind string) int64 {
		t.Helper()
		id := appendRecipientsEvent(t, store, kind, recipientsAgent, `{"id": "`+uuid.NewString()+`"}`, old)
		execFixture(t, ctx, store, fmt.Sprintf("publish event %d as the build before does", id),
			`update event_delivery_state set published_at = $2 where id = $1`, id, old.Add(time.Second))
		writeRecipientRow(t, store, id, "session", "session-reader")
		writeRecipientRow(t, store, id, "role", "reviewer")
		return id
	}
	rowsOf := func(id int64) (rows int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select count(*) from event_recipients where event_id = $1`, id).Scan(&rows); err != nil {
			t.Fatalf("count the rows of event %d: %v", id, err)
		}
		return rows
	}
	comment, issue := event("comment.created"), event("issue.updated")

	deleted, err := store.Pool.Exec(ctx, deletionOfTheBuildBeforeSQL, time.Now().Add(-25*time.Hour), 1000)
	if err != nil {
		t.Fatalf("run the deletion of the build before: %v", err)
	}
	if left := rowsOf(comment); left != 2 {
		t.Errorf("the deletion of the build before left %d rows of the comment, want its 2", left)
	}
	if left := rowsOf(issue); left != 0 || deleted.RowsAffected() != 2 {
		t.Errorf("the deletion of the build before answered %s and left %d rows of the issue's event, want its 2 rows deleted and nothing else", deleted, left)
	}

	execFixture(t, ctx, store, "delete the comment's event", `delete from events where id = $1`, comment)
	if left := rowsOf(comment); left != 0 {
		t.Errorf("after the deletion of its event the comment has %d rows, want none", left)
	}
}
