package goingrun

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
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

func TestAQueuedRunWithNoNodeGetsNoneFromItsRow(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	withoutNode := func(login string, age time.Duration) string {
		t.Helper()
		var id string
		facts.RowWithoutFacts(t, pool, &id, `insert into going_runs (id, author_login, words, created_at, level, mode, line, state, shape)
			values (gen_random_uuid(), $1, 'Who made this row?', now() - make_interval(secs => $2), 'standard', 'ask', 'ask', 'queued', $3)
			returning id::text`, login, age.Seconds(), Shape)
		return id
	}
	claimed := withoutNode("alice", 0)
	claimTestRun(t, pool, "worker", claimed)
	swept := withoutNode("bob", 2*kept)
	if err := Sweep(t.Context(), pool); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var left []string
	var stated int
	if err := pool.QueryRow(t.Context(), `
		select array(select id::text from going_runs where id = any($1::uuid[])),
			(select count(*) from graph_nodes where kind = 'interaction') + (select count(*) from graph_tuples where from_kind = 'interaction')`,
		[]string{claimed, swept}).Scan(&left, &stated); err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0] != claimed || stated != 0 {
		t.Errorf("after the claim and the sweep the rows %q stand with %d facts, want %s alone and no fact", left, stated, claimed)
	}
}
