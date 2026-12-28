package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func orderedItemClasses(shared string) RowSecurityList {
	return RowSecurityList{
		"order_roots": {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 100},
		"order_items": {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 200,
			Parents: from{rowOf("order_roots", "p.id = t.first_root")},
			Targets: from{rowOf("order_roots", "p.id = t.second_root")}},
		shared: {Class: RowSecurityLink, Key: "subject_project", Parties: "subject_parties", EachTarget: true,
			KeyOrder: []string{"kind", "id"}, LockOrder: 300,
			Parents: from{rowOf("order_items", "t.kind = 'order_item' and p.id = t.id")},
			Targets: from{rowOf("order_roots", "t.kind = 'order_item' and p.id = t.attributes ->> 'root'")}},
	}
}

func TestAPropagationTakesAnItemBeforeTheRowThatTheItemPassesItsKeysTo(t *testing.T) {
	t.Parallel()
	for _, shared := range []string{"graph_nodes", "order_facts"} {
		t.Run(shared, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), orderedItemClasses(shared)
			changeRow(t, database, `create table order_roots (id text primary key, project_key text, owner text, parties text[]);
				create table order_items (id text primary key, first_root text, second_root text);
				create table order_facts (kind text, id text, attributes jsonb, primary key (kind, id))`)
			names := []string{"order_roots", "order_items", shared}
			statements, err := rowSecuritySQL(classes, names)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				changeRow(t, database, statements.Columns[name])
			}
			changeRow(t, database, statements.Stamps)
			changeRow(t, database, `insert into order_roots values ('first', null, 'session:first', '{}'), ('second', null, 'session:second', '{}');
				insert into order_items (id, first_root, second_root) values ('item', 'first', 'second')`)
			if shared == "graph_nodes" {
				changeRow(t, database, `insert into graph_nodes (kind, id, attributes, supertag, visibility, state, made_at, made_by, source_event)
					values ('order_item', 'item', '{"root":"first"}', 'order_item', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
			} else {
				changeRow(t, database, `insert into order_facts (kind, id, attributes) values ('order_item', 'item', '{"root":"first"}')`)
			}
			changeRow(t, database, `create function order_gate() returns trigger language plpgsql as $$
				begin
				  if current_setting('order_test.gate', true) = 'on' then perform pg_advisory_xact_lock(95); end if;
				  return null;
				end $$;
				create trigger zzz_order_gate after update on `+shared+` for each row execute function order_gate()`)

			gate, gatePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(95)`); err != nil {
				t.Fatal(err)
			}
			first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := first.Exec(ctx, `select set_config('order_test.gate', 'on', true)`); err != nil {
				t.Fatal(err)
			}
			const placed = `update order_roots set project_key = $1, owner = null, parties = null where id = $2`
			firstAnswered := startRowSecurityStatement(t, ctx, first, placed, "ALPHA", "first")
			if err, early := awaitBlockedBy(t, database, gatePID, firstPID, firstAnswered); early {
				t.Fatalf("the first request did not stop after it wrote the shared row: %v", err)
			}
			second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			secondAnswered := startRowSecurityStatement(t, ctx, second, placed, "BETA", "second")
			if err, early := awaitBlockedBy(t, database, firstPID, secondPID, secondAnswered); early {
				t.Fatalf("the second request did not wait for the first: %v", err)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			finish := func(request string, tx pgx.Tx, answered <-chan error) error {
				err := testwait.Receive(t, "the "+request+" request after the gate opens", answered)
				if err == nil {
					return tx.Commit(ctx)
				}
				if rolled := tx.Rollback(ctx); rolled != nil {
					t.Fatal(rolled)
				}
				return fmt.Errorf("the %s request: %w", request, err)
			}
			firstErr := finish("first", first, firstAnswered)
			secondErr := finish("second", second, secondAnswered)
			if firstErr != nil || secondErr != nil {
				t.Fatalf("a source and an item of it cannot both pass their keys on: %v, %v", firstErr, secondErr)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from order_items t`),
				`{"project_key":"ALPHA", "target_project_keys":["BETA"]}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from `+shared+` t where id = 'item'`),
				`{"subject_project":"ALPHA", "target_project_keys":["ALPHA"]}`)
		})
	}
}
