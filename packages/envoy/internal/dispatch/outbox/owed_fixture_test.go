package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedCountPages(t *testing.T, database *store.Store, count int) {
	t.Helper()
	seedIssue(t, database, "T-1", new("session:s1"))
	for _, query := range []string{
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		 select 'T-1', n, 'message.created', '{"kind":"user","id":"alice"}', '{"body":"count"}', true,
		        timestamptz '2026-12-01 00:00:00+00' + n * interval '1 millisecond'
		 from generate_series(1, $1::int) n`,
		`update issues set last_seq = $1 where key = 'T-1'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), query, count); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{
		`insert into event_recipients_written (event_id) select id from events`,
		`insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		 select id, 'session', 's1', 'route', 1, true, true, created_at from events`,
	} {
		if _, err := database.Pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
}
