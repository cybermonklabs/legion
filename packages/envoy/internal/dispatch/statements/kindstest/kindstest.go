// Package kindstest reads the kinds of nodes and links that a test leaves in its database.
package kindstest

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/statements"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Check makes t fail, when it ends, for each kind of node and of link in the database at databaseURL that has no
// statement. Call it after the cleanup that drops the database is registered, and before the one that closes the
// test's pool. A database that is gone, or that takes no connections, is not read, and the test's log says so.
//
// The view graph_edges costs more to read than all the tables. So it is read only where it can show a new kind: where
// a table that it reads has rows, beside those of the graph, or where no earlier database of the process had the same
// view and the same kinds.
func Check(t testing.TB, databaseURL string) {
	t.Helper()
	testcleanup.Add(t, func() {
		found, err := read(t, databaseURL)
		if notThere(err) {
			t.Logf("the kinds of nodes and links that the test left were not read: %v", err)
			return
		}
		if err != nil {
			t.Errorf("read the kinds of nodes and links that the test left in its database: %v", err)
			return
		}
		for _, problem := range statements.KindRefusals(found) {
			t.Errorf("the test left a kind in its database: %s", problem)
		}
	})
}

func notThere(err error) bool {
	var connecting *pgconn.ConnectError
	var refused *pgconn.PgError
	return errors.As(err, &connecting) && errors.As(err, &refused) &&
		slices.Contains([]string{pgerrcode.InvalidCatalogName, pgerrcode.ObjectNotInPrerequisiteState}, refused.Code)
}

const kindsOfTables = `
do $read$
declare
	relation text;
	part text;
	here jsonb;
	held jsonb := '[]';
begin
	foreach relation in array array['graph_nodes', 'priority_nodes', 'workflow_nodes', 'graph_tuples', 'priority_tuples', 'workflow_tuples'] loop
		if pg_relation_size(to_regclass('public.' || relation)) > 0 then
			part := case when relation like '%nodes' then 'kind, supertag from public.%I'
				else 'kind, from_kind, to_kind from public.%I where to_kind <> ''value''' end;
			execute format('select jsonb_agg(one order by one) from (select distinct ' || part || ') one', relation) into here;
			held := held || coalesce(here, '[]');
		end if;
	end loop;
	perform set_config('kinds.held', held::text, false);
end $read$;
select current_setting('kinds.held'), md5(v.ev_action::text), exists (
	select from pg_depend d join pg_class c on c.oid = d.refobjid
	where d.classid = 'pg_rewrite'::regclass and d.objid = v.oid and d.refclassid = 'pg_class'::regclass
		and c.relkind in ('r', 'p') and c.relname not in ('graph_nodes', 'graph_tuples') and pg_relation_size(c.oid) > 0)
from (select) one left join pg_rewrite v on v.ev_class = to_regclass('public.graph_edges')`

const kindsOfView = `
select coalesce(jsonb_agg(one), '[]')
from (select distinct kind, from_kind, to_kind from public.graph_edges where to_kind <> 'value') one`

var viewsRead sync.Map

func read(t testing.TB, databaseURL string) (statements.Kinds, error) {
	t.Helper()
	var found statements.Kinds
	config, err := pgconn.ParseConfig(testdb.WithConnectDeadline(t, databaseURL))
	if err != nil {
		return found, err
	}
	config.RuntimeParams["statement_timeout"] = "0"
	ctx, cancel := testdb.DropContext(t)
	defer cancel()
	connection, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		return found, err
	}
	defer connection.Close(ctx)

	results, err := connection.Exec(ctx, kindsOfTables).ReadAll()
	if err != nil {
		return found, err
	}
	row := results[len(results)-1].Rows[0]
	held, view, others := row[0], row[1], string(row[2]) == "t"
	if err := add(&found, held); err != nil || view == nil {
		return found, err
	}
	if _, seen := viewsRead.LoadOrStore(string(view)+string(held), true); seen && !others {
		return found, nil
	}
	results, err = connection.Exec(ctx, kindsOfView).ReadAll()
	if err != nil {
		return found, err
	}
	return found, add(&found, results[0].Rows[0][0])
}

func add(found *statements.Kinds, held []byte) error {
	var rows []struct {
		Kind     string `json:"kind"`
		Supertag string `json:"supertag"`
		FromKind string `json:"from_kind"`
		ToKind   string `json:"to_kind"`
	}
	if err := json.Unmarshal(held, &rows); err != nil {
		return err
	}
	for _, row := range rows {
		if row.Supertag != "" {
			found.Nodes = append(found.Nodes, statements.NodeKind{Kind: row.Kind, Type: row.Supertag})
		} else {
			found.Links = append(found.Links, row.Kind)
			found.Ends = append(found.Ends, row.FromKind, row.ToKind)
		}
	}
	return nil
}
