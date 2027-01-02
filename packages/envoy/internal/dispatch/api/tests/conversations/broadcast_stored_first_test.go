//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

// TestABroadcastIsStoredBeforeItsCopies: a copy passes the projects of its agent on to the broadcast when it is stored, so
// the broadcast has to stand by then, whether a copy is a message or a comment. No foreign key says so for a comment, and the
// trigger here refuses a copy that comes first in either table.
func TestABroadcastIsStoredBeforeItsCopies(t *testing.T) {
	t.Parallel()
	listener := envoytest.New(t, apitest.BroadcastSessions...)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
	apitest.SeedExec(t, database, "a refusal of a copy that comes first", `
		create function copy_after_its_broadcast() returns trigger language plpgsql as $$
		begin
			if new.broadcast_id is not null and not exists (select from public.broadcasts b where b.id = new.broadcast_id) then
				raise exception 'the copy in % comes before its broadcast', tg_table_name;
			end if;
			return new;
		end $$;
		create trigger copy_after_its_broadcast before insert on messages for each row execute function copy_after_its_broadcast();
		create trigger copy_after_its_broadcast before insert on comments for each row execute function copy_after_its_broadcast();`)
	sent := apitest.PostBroadcast(t, handler, map[string]any{
		"body": "Status?", "delivery": "btw", "session_ids": []string{"planner", "tester"},
	}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send the broadcast: status=%d body=%s", sent.Code, sent.Body.String())
	}
	var copies int
	if err := database.Pool.QueryRow(t.Context(), `select count(distinct id) from (select id, broadcast_id from messages union all select id, broadcast_id from comments) copied
		where broadcast_id = $1::uuid`, apitest.DecodeBody[apitest.BroadcastResponse](t, sent).ID).Scan(&copies); err != nil || copies != 2 {
		t.Errorf("the broadcast has %d copies (%v), want one for each agent", copies, err)
	}

	if _, err := database.Pool.Exec(t.Context(), `insert into comments (author, body, direct_session_id, broadcast_id, broadcast_position)
		values ('{"kind":"user","id":"alice"}', 'Status?', 'planner', gen_random_uuid(), 0)`); err == nil {
		t.Error("control: a copy without its broadcast is stored, so the trigger would not see one that comes first")
	}
}
