package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InstallGraphTransactionProbe records the identity and held heads at every real
// graph and run-projection write in this test's database.
func InstallGraphTransactionProbe(t testing.TB, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create table graph_write_probe (
			seq bigint generated always as identity primary key, pid integer not null, xid xid8 not null,
			tbl text not null, identity_id text, kind text, id text, tuple_seq bigint,
			held jsonb not null, at timestamptz not null default clock_timestamp())`,
		`create function graph_write_probe() returns trigger language plpgsql as $$
		declare
			identity_id text := nullif(current_setting('dispatch.graph_transaction', true), '');
			held jsonb := coalesce(nullif(current_setting('dispatch.graph_held_nodes', true), ''), '[]')::jsonb;
			kind text;
			id text;
			tuple_seq bigint;
		begin
			if tg_table_name = 'graph_transactions' then
				identity_id := new.id::text;
				select coalesce(jsonb_agg(h.kind || '/' || h.id order by h.kind collate "C", h.id collate "C"), '[]'::jsonb)
				into held from graph_node_heads h where h.locked_xid = pg_current_xact_id();
			elsif tg_table_name = 'graph_nodes' then
				kind := new.kind; id := new.id;
			elsif tg_table_name = 'graph_tuples' then
				kind := new.from_kind; id := new.from_id; tuple_seq := new.seq;
			end if;
			insert into graph_write_probe (pid, xid, tbl, identity_id, kind, id, tuple_seq, held)
			values (pg_backend_pid(), pg_current_xact_id(), tg_table_name, identity_id, kind, id, tuple_seq, held);
			return null;
		end $$`,
		`create trigger graph_write_probe after insert on graph_transactions for each row execute function graph_write_probe()`,
		`create trigger graph_write_probe after insert or update on graph_nodes for each row execute function graph_write_probe()`,
		`create trigger graph_write_probe after insert on graph_tuples for each row execute function graph_write_probe()`,
		`create trigger graph_write_probe after insert or update or delete on going_requests for each row execute function graph_write_probe()`,
		`create trigger graph_write_probe after insert or update or delete on going_events for each row execute function graph_write_probe()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("install the graph transaction probe: %v\n%s", err, statement)
		}
	}
}

// SeedGraphHeads exposes old head versions whose xmax identifies the waiting
// writer's uncommitted head locks. It seeds no graph fact.
func SeedGraphHeads(t testing.TB, database *store.Store, nodes []store.GraphNode) {
	t.Helper()
	for _, node := range nodes {
		if _, err := database.Pool.Exec(context.Background(),
			`insert into graph_node_heads (kind, id) values ($1, $2) on conflict do nothing`, node.Kind, node.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// GraphRowWait records one backend at a held row. The identity is uncommitted;
// RequireGraphIdentity checks that same xid's actual identity after commit.
type GraphRowWait struct {
	XID      string
	Started  time.Time
	Heads    []string
	Identity bool
}

func ReadGraphRowWait(ctx context.Context, holder pgx.Tx, pid uint32) (GraphRowWait, error) {
	var seen GraphRowWait
	err := holder.QueryRow(ctx, `
		select coalesce((select transactionid::text from pg_locks
			where pid = $1 and locktype = 'transactionid' and mode = 'ExclusiveLock' and granted limit 1), ''),
		       coalesce((select min(waitstart) from pg_locks where pid = $1 and not granted), clock_timestamp()),
		       exists (select 1 from pg_locks where pid = $1 and granted and locktype = 'relation'
			and database = (select oid from pg_database where datname = current_database())
			and relation = 'graph_transactions'::regclass and mode = 'RowExclusiveLock'),
		       array(select h.kind || '/' || h.id from graph_node_heads h
			where h.xmax::text = (select transactionid::text from pg_locks
				where pid = $1 and locktype = 'transactionid' and mode = 'ExclusiveLock' and granted limit 1)
			order by h.kind collate "C", h.id collate "C")
	`, pid).Scan(&seen.XID, &seen.Started, &seen.Identity, &seen.Heads)
	return seen, err
}

// CheckGraphRowWait is shared by positive schedules and deliberately late opens.
func CheckGraphRowWait(seen GraphRowWait, declared []store.GraphNode) error {
	if seen.XID == "" || !seen.Identity {
		return fmt.Errorf("row lock observed while no identity row exists (xid %q, identity insert %t)", seen.XID, seen.Identity)
	}
	for _, node := range declared {
		if !slices.Contains(seen.Heads, node.Kind+"/"+node.ID) {
			return fmt.Errorf("first row lock preceded declared head %s/%s (held %v)", node.Kind, node.ID, seen.Heads)
		}
	}
	return nil
}

// RequireGraphIdentity checks every observed write, including tuple from-ends, against the
// committed identity. Protocol zero keeps commit positions and their tuple links unpublished.
func RequireGraphIdentity(t testing.TB, database *store.Store, seen GraphRowWait) string {
	t.Helper()
	ctx := context.Background()
	var identity string
	var opened time.Time
	var protocol, opens, writes, bad int
	if err := database.Pool.QueryRow(ctx, `select id::text, opened_at, protocol from graph_transactions
		where (xid::text::numeric % 4294967296)::text = $1`, seen.XID).Scan(&identity, &opened, &protocol); err != nil {
		t.Fatalf("read the identity of the transaction observed at its row lock: %v", err)
	}
	if opened.After(seen.Started) || protocol != 0 {
		t.Errorf("identity %s opened at %s, after row wait %s, or advertises protocol %d", identity, opened, seen.Started, protocol)
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where tbl = 'graph_transactions'),
		       count(*) filter (where tbl <> 'graph_transactions'),
		       count(*) filter (where identity_id is distinct from $2 or
			(kind is not null and not (held ? (kind || '/' || id))))
		from graph_write_probe where (xid::text::numeric % 4294967296)::text = $1
	`, seen.XID, identity).Scan(&opens, &writes, &bad); err != nil {
		t.Fatal(err)
	}
	if opens != 1 || writes == 0 || bad != 0 {
		t.Errorf("transaction %s: opens=%d writes=%d writes outside its one declared identity=%d", identity, opens, writes, bad)
	}
	var positions, positionedTuples int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from graph_commit_positions where transaction_id = $1::uuid),
		       (select count(*) from graph_tuple_transactions published
			where published.transaction_id = $1::uuid or exists (
				select from graph_write_probe written where written.tuple_seq = published.seq
				and (written.xid::text::numeric % 4294967296)::text = $2))
	`, identity, seen.XID).Scan(&positions, &positionedTuples); err != nil {
		t.Fatal(err)
	}
	if positions != 0 || positionedTuples != 0 {
		t.Errorf("protocol-zero writer published %d commit positions and %d positioned tuples for %s", positions, positionedTuples, identity)
	}
	return identity
}
