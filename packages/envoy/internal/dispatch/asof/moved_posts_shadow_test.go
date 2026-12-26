package asof_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheShadowsReadAMovedPostAtACut(t *testing.T) {
	w := newWorld(t)
	at := func(clock string) time.Time { return when(t, "2026-11-10T"+clock+":00Z") }
	w.project("MOVE", "carol", at("08:00"))
	issue := newIssue("MOVE-1", "MOVE", 1, "A moved post", at("08:00"))
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, at("08:00"))

	const id = "8c3f4e5d-6a7b-4c8d-9e0f-1a2b3c4d5e6f"
	key, target := "MOVE-1", "session:s1"
	message := model.Message{ID: id, IssueKey: &key, Author: alice, Body: "The first words.", Target: &target,
		CreatedAt: at("09:00"), Deliveries: []model.MessageDelivery{}}
	w.exec(`insert into messages (id, issue_key, author, body, target, created_at) values ($1, $2, $3, $4, $5, $6)`,
		id, key, w.encode(alice), message.Body, target, message.CreatedAt)
	w.event(issueOwned(key), "message.created", alice, messagePayload(message), message.CreatedAt)
	if k, n := w.baseAttempt(id, target, "btw", "s1", "sent", message.CreatedAt); k != 1 || n != 1 {
		t.Fatalf("the base's first attempt took (k=%d, n=%d), want (1, 1)", k, n)
	}
	w.event(issueOwned(key), "message.delivery", alice, model.MessageDeliveryEventPayload{
		MessageID: id, Attempt: 1, Delivery: "btw", SessionID: "s1", State: "sent",
	}, at("09:10"))
	edited := message
	edited.Body, edited.EditedAt = "The second words.", new(at("10:00"))
	w.exec(`update messages set body = $2, edited_at = $3 where id = $1`, id, edited.Body, *edited.EditedAt)
	w.keepReplacedBody("message_id", id, message.Body, at("10:00"))
	w.event(issueOwned(key), "message.edited", alice, messagePayload(edited), at("10:00"))

	read := func(cut time.Time) [][]string {
		t.Helper()
		rows, err := w.database.Pool.Query(asof.WithCut(context.Background(), asof.CutAt(cut)), `
			select c.body, coalesce(to_char(c.edited_at at time zone 'UTC', 'HH24:MI'), '-') as edited,
				coalesce(d.state, '-') as state, coalesce(d.session_id, '-') as session, coalesce(d.delivery, '-') as delivery
			from comments c left join comment_deliveries d on d.comment_id = c.id
			where c.id = $1`, id)
		var got [][]string
		for _, row := range scanAll(t, rows, err) {
			got = append(got, []string{row["body"].(string), row["edited"].(string), row["state"].(string),
				row["session"].(string), row["delivery"].(string)})
		}
		return got
	}
	for _, cut := range []struct {
		name string
		at   time.Time
		want [][]string
	}{
		{"before the message", at("08:30"), nil},
		{"before the receipt", at("09:05"), [][]string{{"The first words.", "-", "", "-", ""}}},
		{"after the receipt", at("09:30"), [][]string{{"The first words.", "-", "sent", "s1", "btw"}}},
		{"after the edit", at("10:30"), [][]string{{"The second words.", "10:00", "sent", "s1", "btw"}}},
	} {
		if got := read(cut.at); !slices.EqualFunc(got, cut.want, slices.Equal[[]string]) {
			t.Errorf("the moved post %s reads %q, want %q", cut.name, got, cut.want)
		}
	}
}

func (w world) baseAttempt(post, target, delivery, session, state string, created time.Time) (k, n int) {
	w.t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		w.t.Fatalf("begin the base's attempt: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string, args ...any) {
		w.t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			w.t.Fatalf("write the base's attempt: %v", err)
		}
	}
	if active, err := store.EnterPostAttemptWrite(ctx, tx, []string{post}); err != nil || !active {
		w.t.Fatalf("enter the base's attempt: active %t, %v", active, err)
	}
	if err := tx.QueryRow(ctx, `select post_attempt, comment_attempt from public.reserve_post_attempt($1, $2)`,
		post, target).Scan(&k, &n); err != nil {
		w.t.Fatalf("reserve the base's attempt of %s to %s: %v", post, target, err)
	}
	exec(`insert into message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, post, k, target, n, delivery, session, state, created)
	if err := tx.Commit(ctx); err != nil {
		w.t.Fatalf("commit the base's attempt: %v", err)
	}
	return k, n
}

func TestMovedPostReceiptsUseLegacyAttemptAliasesAtACut(t *testing.T) {
	w := newWorld(t)
	at := func(clock string) time.Time { return when(t, "2026-11-10T"+clock+":00Z") }
	w.project("ALIAS", "carol", at("08:00"))
	for index, key := range []string{"ALIAS-1", "ALIAS-2"} {
		issue := newIssue(key, "ALIAS", index+1, "Historical attempt aliases", at("08:00"))
		w.insertIssue(issue)
		w.issueEvent("issue.created", issue, at("08:00"))
	}
	const post = "8c3f4e5d-6a7b-4c8d-9e0f-000000000001"
	const reply = "8c3f4e5d-6a7b-4c8d-9e0f-000000000002"
	tx, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	seed := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("seed historical attempt aliases: %v", err)
		}
	}
	seed(`select set_config('dispatch.mirroring', 'on', true)`)
	seed(`insert into comments (id, issue_key, author, body, moved, created_at)
		values ($1, 'ALIAS-1', $3, 'The same stored body.', true, $4),
			($2, 'ALIAS-1', $3, 'The reply.', true, $5)`,
		post, reply, w.encode(alice), at("09:00"), at("10:00"))
	if err := storetest.AttemptHistoryIn(t.Context(), tx, func(pgx.Tx) error {
		seed(`insert into comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, state, reply_id, created_at)
			values ($1, 'session:decoy', 1, 1, 'steer', null, 'sent', null, $3),
				($1, 'role:reviewer', 1, 2, 'steer', null, 'sent', $2, $3),
				($1, 'session:decoy', 2, 3, 'steer', null, 'sent', null, $3)`,
			post, reply, at("09:00"))
		return nil
	}); err != nil {
		t.Fatalf("seed historical attempt aliases: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.event(issueOwned("ALIAS-1"), "message.created", alice,
		map[string]any{"id": post, "body": "The same stored body."}, at("09:00"))
	receipt := func(ownerKey, kind, target, state, session, clock string, attempt int) {
		t.Helper()
		payload := map[string]any{"attempt": attempt, "delivery": "steer", "session_id": session, "state": state}
		if kind == "message.delivery" {
			payload["message_id"] = post
		} else {
			payload["comment_id"] = post
		}
		if target != "-" {
			payload["target"] = target
		}
		if state == "failed" {
			payload["error"] = "not available"
		}
		w.event(issueOwned(ownerKey), kind, alice, payload, at(clock))
	}
	receipt("ALIAS-1", "message.delivery", "-", "failed", "", "09:10", 2)
	receipt("ALIAS-1", "message.delivery", "", "queued", "", "09:20", 2)
	retainedSessions := func(wantSession any) {
		t.Helper()
		rows, err := w.database.Pool.Query(t.Context(), `
			select target, attempt, post_attempt, session_id from comment_deliveries
			where comment_id = $1 order by target, attempt`, post)
		got := scanAll(t, rows, err)
		if len(got) != 3 {
			t.Fatalf("read %v, want retained A1, B1 and A2", got)
		}
		for index, want := range []struct {
			target       string
			local, alias int32
		}{
			{"role:reviewer", 1, 2},
			{"session:decoy", 1, 1},
			{"session:decoy", 2, 3},
		} {
			row := got[index]
			if row["target"] != want.target || row["attempt"] != want.local || row["post_attempt"] != want.alias ||
				row["session_id"] != wantSession {
				t.Errorf("retained attempt reads %v, want (%s,%d,k%d) with session %v",
					row, want.target, want.local, want.alias, wantSession)
			}
		}
	}
	retainedSessions(nil)
	pinned, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Rollback(context.Background()) }()
	if _, err := pinned.Exec(t.Context(), `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pinned.Exec(t.Context(), `update comment_deliveries set session_id = 'shared-holder' where comment_id = $1`, post); err != nil {
		t.Fatal(err)
	}
	if err := pinned.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	retainedSessions("shared-holder")
	receipt("ALIAS-1", "message.delivery", "-", "sent", "shared-holder", "09:30", 2)
	receipt("ALIAS-1", "message.delivery", "role:reviewer", "queued", "shared-holder", "09:36", 2)
	receipt("ALIAS-1", "message.delivery", "role:reviewer", "sent", "shared-holder", "09:38", 2)
	receipt("ALIAS-2", "message.delivery", "role:reviewer", "failed", "shared-holder", "09:40", 2)
	receipt("ALIAS-1", "message.delivery", "session:decoy", "failed", "shared-holder", "09:45", 2)
	receipt("ALIAS-1", "message.delivery", "-", "failed", "shared-holder", "09:50", 4)
	receipt("ALIAS-1", "comment.delivery", "session:decoy", "failed", "shared-holder", "10:10", 2)
	receipt("ALIAS-1", "message.delivery", "role:reviewer", "failed", "shared-holder", "10:20", 2)

	for _, cut := range []struct {
		name       string
		clock      string
		state      string
		error      string
		session    string
		decoyState string
		answered   bool
	}{
		{name: "before the post", clock: "08:30"},
		{name: "before the receipt", clock: "09:05"},
		{name: "legacy number differs from local number", clock: "09:15", state: "failed", error: "not available"},
		{name: "empty target keeps the alias", clock: "09:25", state: "queued"},
		{name: "newest matching receipt wins", clock: "09:35", state: "sent", session: "shared-holder"},
		{name: "exact target keeps the alias", clock: "09:37", state: "queued", session: "shared-holder"},
		{name: "another owner cannot replace the receipt", clock: "09:42", state: "sent", session: "shared-holder"},
		{name: "another target cannot redirect the alias", clock: "09:47", state: "sent", session: "shared-holder"},
		{name: "missing alias cannot date another attempt", clock: "09:55", state: "sent", session: "shared-holder"},
		{name: "comment receipt keeps its local address", clock: "10:15", state: "sent", session: "shared-holder", decoyState: "failed", answered: true},
		{name: "reply wins over a newer failed receipt", clock: "10:25", state: "sent", session: "shared-holder", decoyState: "failed", answered: true},
	} {
		t.Run(cut.name, func(t *testing.T) {
			rows, err := w.database.Pool.Query(asof.WithCut(t.Context(), asof.CutAt(at(cut.clock))), `
				select d.target, d.attempt, d.post_attempt, d.state,
					coalesce(d.session_id, '-') as session, d.delivery,
					coalesce(d.error, '-') as error, coalesce(d.reply_id::text, '-') as reply
				from comments c join comment_deliveries d on d.comment_id = c.id
				where c.id = $1 order by d.target, d.attempt`, post)
			got := scanAll(t, rows, err)
			if cut.clock == "08:30" {
				if len(got) != 0 {
					t.Fatalf("read %v before the post existed", got)
				}
				return
			}
			if len(got) != 3 {
				t.Fatalf("read %v, want retained A1, B1 and A2", got)
			}
			wantReply, wantError := "-", "-"
			if cut.answered {
				wantReply = reply
			}
			if cut.error != "" {
				wantError = cut.error
			}
			for index, want := range []struct {
				target       string
				local, alias int32
				state, error string
				reply        string
				session      string
			}{
				{"role:reviewer", 1, 2, cut.state, wantError, wantReply, cut.session},
				{"session:decoy", 1, 1, "", "-", "-", ""},
				{"session:decoy", 2, 3, cut.decoyState, "-", "-", "shared-holder"},
			} {
				if want.state == "failed" {
					want.error = "not available"
				}
				session, delivery := "-", ""
				if want.state != "" {
					delivery = "steer"
					if want.session != "" {
						session = want.session
					}
				}
				row := got[index]
				if row["target"] != want.target || row["attempt"] != want.local || row["post_attempt"] != want.alias ||
					row["state"] != want.state || row["session"] != session || row["delivery"] != delivery ||
					row["error"] != want.error || row["reply"] != want.reply {
					t.Errorf("attempt %q reads %v, want (%d,%d) state=%q session=%q delivery=%q error=%q reply=%q",
						want.target, row, want.local, want.alias, want.state, session, delivery, want.error, want.reply)
				}
			}
		})
	}
}
