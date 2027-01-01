// Package kindstest reads the kinds of nodes and links that a test leaves in its database.
package kindstest

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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
// It reads Tables and not the view graph_edges, which costs more than all of them: each kind that the view gives stands
// in one of Tables or is a word of its definition, which TestEveryKindOfTheViewSaysWhatItIs reads once. A table of one of
// these names that has no column for a kind is a test's own, and is not read.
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

// Tables are the tables whose rows name a kind, of nodes and of links.
var Tables = struct{ Nodes, Links []string }{
	Nodes: []string{"graph_nodes", "priority_nodes", "workflow_nodes"},
	Links: []string{"graph_tuples", "priority_tuples", "workflow_tuples", "refs", "block_refs", "comment_block_refs", "ask_block_refs", "message_block_refs"},
}

const kindsOfTables = `
do $read$
declare
	relation text;
	part text;
	here jsonb;
	held jsonb := '[]';
begin
	foreach relation in array string_to_array('%s', ' ') loop
		if pg_relation_size(to_regclass('public.' || relation)) > 0
			and exists (select from pg_attribute where attrelid = to_regclass('public.' || relation) and attname = 'kind') then
			part := case when relation like '%%nodes' then 'kind, supertag from public.%%I'
				when relation like '%%block_refs' then 'kind, to_kind from public.%%I'
				else 'kind, from_kind, to_kind from public.%%I where to_kind <> ''value''' end;
			execute format('select jsonb_agg(one) from (select distinct ' || part || ') one', relation) into here;
			held := held || coalesce(here, '[]');
		end if;
	end loop;
	perform set_config('kinds.held', held::text, false);
end $read$;
select current_setting('kinds.held')`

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

	results, err := connection.Exec(ctx, fmt.Sprintf(kindsOfTables, strings.Join(slices.Concat(Tables.Nodes, Tables.Links), " "))).ReadAll()
	if err != nil {
		return found, err
	}
	var rows []struct {
		Kind     string `json:"kind"`
		Supertag string `json:"supertag"`
		FromKind string `json:"from_kind"`
		ToKind   string `json:"to_kind"`
	}
	if err := json.Unmarshal(results[len(results)-1].Rows[0][0], &rows); err != nil {
		return found, err
	}
	for _, row := range rows {
		if row.Supertag != "" {
			found.Nodes = append(found.Nodes, statements.NodeKind{Kind: row.Kind, Type: row.Supertag})
			continue
		}
		found.Links = append(found.Links, row.Kind)
		found.Ends = append(found.Ends, row.ToKind)
		if row.FromKind != "" {
			found.Ends = append(found.Ends, row.FromKind)
		}
	}
	return found, nil
}
