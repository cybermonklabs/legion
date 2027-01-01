package outbox

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func seedCountPages(t *testing.T, database *store.Store, count int) {
	t.Helper()
	seedIssue(t, database, "T-1", new("session:s1"))
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'T-1', n, 'message.created', '{"kind":"user","id":"alice"}', '{"body":"count"}', true,
		       timestamptz '2026-12-01 00:00:00+00' + n * interval '1 millisecond'
		from generate_series(1, $1::int) n`, count); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), "update issues set last_seq = $1 where key = 'T-1'", count); err != nil {
		t.Fatal(err)
	}
}
