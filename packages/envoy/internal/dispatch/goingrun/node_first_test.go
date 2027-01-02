package goingrun

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCreateWritesTheNodeFirst(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	execTest(t, pool, `
		create function refuse_a_run_before_its_node() returns trigger language plpgsql as $$
		begin
			if not exists (select from graph_nodes where kind = 'interaction' and id = new.id::text)
				or not exists (select from graph_tuples where from_kind = 'interaction' and from_id = new.id::text and kind = 'conversation') then
				raise exception 'queued run % comes before its node', new.id;
			end if;
			if new.author_login is null or new.created_at is null or new.conversation_id is null then
				raise exception 'queued run % leaves a value to the fill, which reads the node and the fact again', new.id;
			end if;
			return new;
		end $$`)
	execTest(t, pool, `create trigger a_node_comes_first before insert on going_runs for each row execute function refuse_a_run_before_its_node()`)
	for name, login := range map[string]string{"a login": "alice", "a login that no fact can name": strings.Repeat("a", graphstore.MaxAddressBytes+1)} {
		t.Run(name, func(t *testing.T) {
			first := createTestRun(t, pool, login)
			execTest(t, pool, `update going_runs set state = 'done', finished_at = now() where id = $1`, first.ID)
			next, err := createRun(t.Context(), pool, login, &first.ID)
			if err != nil {
				t.Fatalf("ask again in the same conversation: %v", err)
			}
			for run, conversation := range map[string]string{first.ID: first.ID, next.ID: first.ID} {
				var gotLogin, gotConversation string
				var at time.Time
				if err := pool.QueryRow(t.Context(), `select author_login, conversation_id::text, created_at from going_runs where id = $1::uuid`, run).
					Scan(&gotLogin, &gotConversation, &at); err != nil {
					t.Fatal(err)
				}
				node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](t.Context(), pool, graphstore.KindInteraction, run)
				if err != nil || !held {
					t.Fatalf("read the node of queued run %s: held %t, %v", run, held, err)
				}
				if gotLogin != login || gotConversation != conversation || !at.Equal(node.MadeAt) || at.IsZero() {
					t.Errorf("queued run %s has a login of %d bytes, conversation %s and time %s, want %d bytes, %s and the node's %s",
						run, len(gotLogin), gotConversation, at, len(login), conversation, node.MadeAt)
				}
			}
		})
	}
}
