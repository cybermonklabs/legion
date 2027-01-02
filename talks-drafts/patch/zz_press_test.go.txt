//go:build testhooks

package inbox_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestZZPressOfAThousand(t *testing.T) {
	rig := newSeenRig(t)
	apitest.SeedExec(t, rig.database, "a thousand conversations", `
		with roots as (
			insert into comments (direct_session_id, author, body, created_at)
			select $1, jsonb_build_object('kind', 'user', 'id', $2::text), 'Is it lit?', now() - interval '1 day' + n * interval '1 second'
			from generate_series(1, 1000) n returning id, created_at
		)
		select count(*) from roots`, seenSessions[countsPublicProject], seenReader)
	apitest.SeedExec(t, rig.database, "three replies each", `
		insert into comments (reply_to, direct_session_id, author, body, created_at)
		select root.id, root.direct_session_id, jsonb_build_object('kind', 'session', 'id', root.direct_session_id), 'It burns.', root.created_at + n * interval '1 minute'
		from comments root, generate_series(1, 3) n where root.direct_session_id = $1 and root.reply_to is null`, seenSessions[countsPublicProject])
	now := testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano)
	for name, body := range []map[string]any{
		{"read_through": "2026-01-01T00:00:00Z", "kind": []string{"agent"}}, {"read_through": now, "kind": []string{"agent"}},
	} {
		began := time.Now()
		answer := rig.send(t, http.MethodPost, "/api/v1/me/inbox/read", body)
		t.Logf("read %d: %d %s in %s", name, answer.Code, answer.Body.String(), time.Since(began))
	}
	for range 2 {
		for _, restore := range []bool{false, true} {
			began := time.Now()
			answer := rig.send(t, http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": now, "kind": []string{"agent"}, "restore": restore})
			t.Logf("restore %t: %d %s in %s", restore, answer.Code, answer.Body.String(), time.Since(began))
		}
	}
}
