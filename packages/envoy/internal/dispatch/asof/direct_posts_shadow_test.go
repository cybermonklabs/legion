package asof_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// No event dates this attempt, so only its own row says when it got its place in the queue, was tried and ended.
func TestTheShadowDatesAnAttemptsSendingByItsOwnRow(t *testing.T) {
	w := newWorld(t)
	const post = "5f0c1b2a-3d4e-4f5a-8b6c-9d0e1f2a3b4c"
	at := func(clock string) time.Time { return when(t, "2026-11-10T"+clock+":00Z") }
	w.exec(`insert into comments (id, direct_session_id, author, body, created_at)
		values ($1, 's1', $2, 'A post that waits.', $3)`, post, w.encode(alice), at("09:00"))
	w.event(owner{}, "comment.created", alice, map[string]any{"id": post, "body": "A post that waits."}, at("09:00"))
	w.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at,
			send_event_id, send_event_owner, send_event_seq, send_key, send_queued_at, send_tries, send_first_tried_at, send_next_try_at,
			send_last_error, send_holder, send_holder_epoch, send_ended_at, send_outcome, send_receipt_event_id, send_ended_envelopes)
		values ($1, 'session:s1', 1, 'steer', 's1', 'failed', $2,
			41, 'session:s1', 7, 'the key', $2, 3, $3, $4, 'not sent: no route', 's2', 5, $5, 'failed', 42, '{"env-1": {"forward_unconfirmed": true}}')`,
		post, at("09:00"), at("09:10"), at("09:30"), at("09:20"))

	queued := `"send_event_id": 41, "send_event_owner": "session:s1", "send_event_seq": 7, "send_key": "the key"`
	for _, cut := range []struct {
		name, at, want string
	}{
		{"before the first try", "09:05", `{` + queued + `, "send_queued_at": "09:00"}`},
		{"after the first try", "09:15", `{` + queued + `, "send_queued_at": "09:00", "send_first_tried_at": "09:10"}`},
		{"after the end", "09:25", `{` + queued + `, "send_queued_at": "09:00", "send_first_tried_at": "09:10", "send_ended_at": "09:20",
			"send_outcome": "failed", "send_tries": 3, "send_last_error": "not sent: no route", "send_receipt_event_id": 42}`},
	} {
		var got string
		var same bool
		if err := w.database.Pool.QueryRow(asof.WithCut(context.Background(), asof.CutAt(at(cut.at))), `
			select held::text, held = $2::jsonb from comment_deliveries d cross join lateral (
				select jsonb_object_agg(field.key, case when field.key like '%\_at' then to_jsonb(to_char((field.value #>> '{}')::timestamptz at time zone 'UTC', 'HH24:MI'))
					else field.value end) as held
				from jsonb_each(jsonb_strip_nulls(to_jsonb(d))) field where field.key like 'send\_%') sending
			where d.comment_id = $1`, post, cut.want).Scan(&got, &same); err != nil {
			t.Fatal(err)
		}
		if !same {
			t.Errorf("the sending %s is %s, want %s", cut.name, got, cut.want)
		}
	}
}

// A read at a cut gives a post of a direct conversation and its attempt as they stood then. The
// post's session is the row's. An attempt's urgency and connected_only are the row's once its
// receipt, an event of no owner as a direct message's is, dates it, its take and its withdrawal
// the row's from their own times on, and its command outcome the row's once recorded, each null
// before.
func TestTheShadowsDateADirectPostsSessionAndItsAttemptsActs(t *testing.T) {
	w := newWorld(t)
	const (
		attempted = "6a1d2c3b-4e5f-4a6b-8c7d-0e1f2a3b4c5d"
		direct    = "7b2e3d4c-5f6a-4b7c-9d8e-1f2a3b4c5d6e"
	)
	at := func(clock string) time.Time { return when(t, "2026-11-10T"+clock+":00Z") }
	w.exec(`insert into comments (id, direct_session_id, author, body, created_at)
		values ($1, 's1', $2, 'A post with an attempt.', $3)`, attempted, w.encode(alice), at("09:00"))
	w.exec(`insert into comments (id, direct_session_id, author, body, created_at)
		values ($1, 's1', $2, 'A direct post.', $3)`, direct, w.encode(alice), at("09:00"))
	for _, id := range []string{attempted, direct} {
		w.event(owner{}, "comment.created", alice, map[string]any{"id": id, "body": "A post."}, at("09:00"))
	}
	w.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at,
			urgency, connected_only, accepted_at, accepted_as, withdrawn_at, command_outcome, command_outcome_at)
		values ($1, 'session:s1', 1, 'steer', 's1', 'sent', $2, 'high', 'connected_only', $3, 'user_turn', $4, 'ran', $5)`,
		attempted, at("09:00"), at("09:20"), at("09:30"), at("09:40"))
	w.event(owner{}, "comment.delivery", sessionActor("s1"), map[string]any{
		"comment_id": attempted, "target": "session:s1", "attempt": 1, "delivery": "steer", "state": "sent", "session_id": "s1",
	}, at("09:10"))

	read := func(cut time.Time, id string) []string {
		t.Helper()
		rows, err := w.database.Pool.Query(asof.WithCut(context.Background(), asof.CutAt(cut)), `
			select coalesce(c.direct_session_id, '-') as session, coalesce(d.state, '-') as state,
				coalesce(d.urgency, '-') as urgency, coalesce(d.connected_only, '-') as connected,
				coalesce(to_char(d.accepted_at at time zone 'UTC', 'HH24:MI'), '-') as accepted,
				coalesce(d.accepted_as, '-') as accepted_as,
				coalesce(to_char(d.withdrawn_at at time zone 'UTC', 'HH24:MI'), '-') as withdrawn,
				coalesce(d.command_outcome, '-') as outcome,
				coalesce(to_char(d.command_outcome_at at time zone 'UTC', 'HH24:MI'), '-') as outcome_at,
				c.search is null as unsearched
			from comments c left join comment_deliveries d on d.comment_id = c.id
			where c.id = $1`, id)
		got := scanAll(t, rows, err)
		if len(got) != 1 {
			t.Fatalf("comment %s at the cut %s answers %d rows, want one", id, asof.CutAt(cut), len(got))
		}
		if !got[0]["unsearched"].(bool) {
			t.Errorf("comment %s at the cut %s holds a search vector, which a post with no issue and no document never holds", id, asof.CutAt(cut))
		}
		row := got[0]
		return []string{row["session"].(string), row["state"].(string), row["urgency"].(string), row["connected"].(string),
			row["accepted"].(string), row["accepted_as"].(string), row["withdrawn"].(string), row["outcome"].(string), row["outcome_at"].(string)}
	}
	for _, cut := range []struct {
		name string
		at   time.Time
		want []string
	}{
		{"before the receipt", at("09:05"), []string{"s1", "", "-", "-", "-", "-", "-", "-", "-"}},
		{"after the receipt", at("09:15"), []string{"s1", "sent", "high", "connected_only", "-", "-", "-", "-", "-"}},
		{"after the take", at("09:25"), []string{"s1", "sent", "high", "connected_only", "09:20", "user_turn", "-", "-", "-"}},
		{"after the withdrawal", at("09:35"), []string{"s1", "sent", "high", "connected_only", "09:20", "user_turn", "09:30", "-", "-"}},
		{"after the outcome", at("09:45"), []string{"s1", "sent", "high", "connected_only", "09:20", "user_turn", "09:30", "ran", "09:40"}},
	} {
		if got := read(cut.at, attempted); !slices.Equal(got, cut.want) {
			t.Errorf("the post and its attempt %s are %q, want %q", cut.name, got, cut.want)
		}
	}
	want := []string{"s1", "-", "-", "-", "-", "-", "-", "-", "-"}
	if got := read(at("09:05"), direct); !slices.Equal(got, want) {
		t.Errorf("the direct post just after its insert is %q, want %q: its session is the row's from its insert", got, want)
	}
}

// A read at a cut gives the write receipt of a direct post's attempt as it stood then: unknown
// before the take's promise, pending from the promise, and written from the receipt. The written
// step overwrites write_receipt_at, so the promise's own time dates the pending step. An attempt
// written with no promise is unknown until its receipt.
func TestTheShadowDatesAWriteReceiptFromThePromiseThatCameBeforeIt(t *testing.T) {
	w := newWorld(t)
	const (
		promised   = "3c4d5e6f-7a8b-4c9d-8e1f-2a3b4c5d6e7f"
		unpromised = "4d5e6f7a-8b9c-4d1e-9f2a-3b4c5d6e7f80"
	)
	at := func(clock string) time.Time { return when(t, "2026-11-10T"+clock+":00Z") }
	for _, id := range []string{promised, unpromised} {
		w.exec(`insert into comments (id, direct_session_id, author, body, created_at)
			values ($1, 's1', $2, 'A Send that asks to be saved.', $3)`, id, w.encode(alice), at("09:00"))
		w.event(owner{}, "comment.created", alice, map[string]any{"id": id, "body": "A Send."}, at("09:00"))
	}
	w.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at,
			accepted_at, accepted_as, write_receipt, write_receipt_at, write_receipt_promised_at)
		values ($1, 'session:s1', 1, 'steer', 's1', 'sent', $2, $3, 'user_turn', 'written', $4, $3)`,
		promised, at("09:00"), at("09:20"), at("09:40"))
	w.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at,
			accepted_at, accepted_as, write_receipt, write_receipt_at)
		values ($1, 'session:s1', 1, 'steer', 's1', 'sent', $2, $3, 'user_turn', 'written', $4)`,
		unpromised, at("09:00"), at("09:20"), at("09:40"))

	read := func(cut time.Time, id string) []string {
		t.Helper()
		rows, err := w.database.Pool.Query(asof.WithCut(context.Background(), asof.CutAt(cut)), `
			select coalesce(d.write_receipt, '-') as receipt,
				coalesce(to_char(d.write_receipt_at at time zone 'UTC', 'HH24:MI'), '-') as receipt_at
			from comment_deliveries d where d.comment_id = $1`, id)
		got := scanAll(t, rows, err)
		if len(got) != 1 {
			t.Fatalf("the attempt of %s at the cut %s answers %d rows, want one", id, asof.CutAt(cut), len(got))
		}
		return []string{got[0]["receipt"].(string), got[0]["receipt_at"].(string)}
	}
	for _, cut := range []struct {
		name string
		at   time.Time
		want []string
	}{
		{"before the promise", at("09:15"), []string{"-", "-"}},
		{"after the promise", at("09:25"), []string{"pending", "09:20"}},
		{"after the receipt", at("09:45"), []string{"written", "09:40"}},
	} {
		if got := read(cut.at, promised); !slices.Equal(got, cut.want) {
			t.Errorf("the promised attempt's receipt %s is %q, want %q", cut.name, got, cut.want)
		}
	}
	for _, cut := range []struct {
		name string
		at   time.Time
		want []string
	}{
		{"before the receipt", at("09:25"), []string{"-", "-"}},
		{"after the receipt", at("09:45"), []string{"written", "09:40"}},
	} {
		if got := read(cut.at, unpromised); !slices.Equal(got, cut.want) {
			t.Errorf("the unpromised attempt's receipt %s is %q, want %q", cut.name, got, cut.want)
		}
	}
}
