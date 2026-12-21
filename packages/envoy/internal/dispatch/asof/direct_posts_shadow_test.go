package asof_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// A read at a cut gives a post of a direct conversation and its attempt as they stood then. The
// post's session is the row's from its insert, but on a carried post to a role, whose session the
// send of an attempt writes: there it is null before the attempt's receipt names that session. An
// attempt's urgency and connected_only are the row's once its receipt dates it, its take and its
// withdrawal the row's from their own times on, and its command outcome the row's once recorded,
// each null before. The receipts of such a post are events of no owner, as a direct message's are.
func TestTheShadowsDateADirectPostsSessionAndItsAttemptsActs(t *testing.T) {
	w := newWorld(t)
	const (
		carried = "6a1d2c3b-4e5f-4a6b-8c7d-0e1f2a3b4c5d"
		direct  = "7b2e3d4c-5f6a-4b7c-9d8e-1f2a3b4c5d6e"
	)
	at := func(clock string) time.Time { return when(t, "2026-11-10T"+clock+":00Z") }
	w.exec(`insert into comments (id, direct_session_id, carried_role, author, body, created_at)
		values ($1, 's1', 'role:reviewer', $2, 'A post to a role.', $3)`, carried, w.encode(alice), at("09:00"))
	w.exec(`insert into comments (id, direct_session_id, author, body, created_at)
		values ($1, 's1', $2, 'A direct post.', $3)`, direct, w.encode(alice), at("09:00"))
	for _, id := range []string{carried, direct} {
		w.event(owner{}, "comment.created", alice, map[string]any{"id": id, "body": "A post."}, at("09:00"))
	}
	w.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at,
			urgency, connected_only, accepted_at, accepted_as, withdrawn_at, command_outcome, command_outcome_at)
		values ($1, 'role:reviewer', 1, 'steer', 's1', 'sent', $2, 'high', 'connected_only', $3, 'user_turn', $4, 'ran', $5)`,
		carried, at("09:00"), at("09:20"), at("09:30"), at("09:40"))
	w.event(owner{}, "comment.delivery", sessionActor("s1"), map[string]any{
		"comment_id": carried, "target": "role:reviewer", "attempt": 1, "delivery": "steer", "state": "sent", "session_id": "s1",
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
		{"before the receipt", at("09:05"), []string{"-", "", "-", "-", "-", "-", "-", "-", "-"}},
		{"after the receipt", at("09:15"), []string{"s1", "sent", "high", "connected_only", "-", "-", "-", "-", "-"}},
		{"after the take", at("09:25"), []string{"s1", "sent", "high", "connected_only", "09:20", "user_turn", "-", "-", "-"}},
		{"after the withdrawal", at("09:35"), []string{"s1", "sent", "high", "connected_only", "09:20", "user_turn", "09:30", "-", "-"}},
		{"after the outcome", at("09:45"), []string{"s1", "sent", "high", "connected_only", "09:20", "user_turn", "09:30", "ran", "09:40"}},
	} {
		if got := read(cut.at, carried); !slices.Equal(got, cut.want) {
			t.Errorf("the carried post and its attempt %s are %q, want %q", cut.name, got, cut.want)
		}
	}
	want := []string{"s1", "-", "-", "-", "-", "-", "-", "-", "-"}
	if got := read(at("09:05"), direct); !slices.Equal(got, want) {
		t.Errorf("the direct post just after its insert is %q, want %q: its session is the row's from its insert", got, want)
	}
}
