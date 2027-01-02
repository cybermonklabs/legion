package docs

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	addressOfHeld = `(select a.ref_key from artifacts a where a.id = $1::uuid)`
	// Read by key for each block the index ever held: a like over the whole table finds no index.
	idsOfHeld = `(select ` + addressOfHeld + ` || '#' || held.block_id from (
		select block_id from document_block_texts where artifact_id = $1::uuid
		union select block_id from document_blocks where artifact_id = $1::uuid) held)`
	blockNodesOf  = `kind = '` + refs.BlockNodeKind + `' and id in ` + idsOfHeld
	blockTuplesOf = `from_kind = '` + refs.BlockNodeKind + `' and from_id in ` + idsOfHeld
)

type keptRows struct{ table, where string }

// The nodes and tuples come first: which of them are the document's is read from the tables after them.
var indexRows = []keptRows{
	{"graph_nodes", blockNodesOf},
	{"graph_tuples", blockTuplesOf},
	{"block_refs", `artifact_id = $1::uuid`},
	{"refs", `from_kind = 'artifact' and from_id = $1::uuid::text`},
	{"document_blocks", `artifact_id = $1::uuid`},
	{"document_block_texts", `artifact_id = $1::uuid`},
	{"document_indexed_versions", `artifact_id = $1::uuid`},
	{"document_block_versions", `artifact_id = $1::uuid`},
}

func keptTable(name, table string) string { return "kept_" + name + "_" + table }

// withoutTriggers runs statement with no trigger and no foreign key: the tuples take no delete otherwise.
func withoutTriggers(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}); err != nil {
		t.Fatalf("run %.200s: %v", strings.Join(strings.Fields(statement), " "), err)
	}
}

func writableColumns(t *testing.T, database *store.Store, table string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select quote_ident(attname::text) from pg_attribute
		where attrelid = $1::text::regclass and attnum > 0 and not attisdropped and attgenerated = ''
		order by attnum`, "public."+table)
	if err != nil {
		t.Fatalf("list the columns of %s: %v", table, err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the columns of %s: %v", table, err)
	}
	return columns
}

// A request of several statements takes no argument, so the document's id stands in their text.
func inOneRequest(t *testing.T, database *store.Store, document, statements string) {
	t.Helper()
	withoutTriggers(t, database, strings.ReplaceAll(statements, "$1", "'"+document+"'"))
}

func keepRows(t *testing.T, database *store.Store, document, name string, kept []keptRows) {
	t.Helper()
	var statements strings.Builder
	keep := func(table, read, where string) {
		fmt.Fprintf(&statements, "drop table if exists %[1]s; create table %[1]s as select * from %[2]s where %[3]s; analyze %[1]s;\n", keptTable(name, table), read, where)
	}
	for _, rows := range kept {
		keep(rows.table, rows.table, rows.where)
		if rows.table == "graph_tuples" {
			keep("stated_tuples", "("+storetest.StatedRowsSQL+") stated", rows.where)
		}
	}
	inOneRequest(t, database, document, statements.String())
}

func restoreRows(t *testing.T, database *store.Store, document, name string, kept []keptRows) {
	t.Helper()
	var deletes, inserts strings.Builder
	for _, rows := range kept {
		columns := strings.Join(writableColumns(t, database, rows.table), ", ")
		fmt.Fprintf(&deletes, "delete from %s where %s;\n", rows.table, rows.where)
		fmt.Fprintf(&inserts, "insert into %[1]s (%[2]s) select %[2]s from %[3]s;\n", rows.table, columns, keptTable(name, rows.table))
	}
	inOneRequest(t, database, document, deletes.String()+inserts.String())
}

const indexEqual = "equal to that of a pass alone"

type comparedRows struct {
	what, rows string
	// dated rows say when a batch wrote, so they are equal only where no version came between two batches.
	dated bool
}

// A list keeps the marker that it had when its words last changed, so a version between two batches can leave it another
// one than a pass alone does.
func firstMarkerOf(column string) string {
	return `regexp_replace(` + column + `, '^[*] ', '- ', 'gn')`
}

// The date and the position of a link, and the time at which a row was inserted, depend on the batch in every case.
var comparedIndexRows = []comparedRows{
	{what: "blocks", rows: `select block_id, node_id, node_kind, node_address, type, case when type <> 'bullet_list' then text_sha256 end,
		` + firstMarkerOf("excerpt") + `, parent_block_id, rank() over (order by position) from kept_%[1]s_document_blocks`},
	{what: "lists", dated: true, rows: `select block_id, text_sha256, excerpt from kept_%[1]s_document_blocks where type = 'bullet_list'`},
	{what: "dates of blocks", dated: true, rows: `select block_id, changed_version, changed_at from kept_%[1]s_document_blocks`},
	{what: "newest texts", rows: `select distinct on (block_id) block_id, ` + firstMarkerOf("kept_text") + ` from kept_%[1]s_document_block_texts
		where block_id in (select block_id from kept_%[1]s_document_blocks) order by block_id, version desc`},
	{what: "links", rows: `select block_id, from_node, node_kind, node_address, to_kind, to_id, kind, to_types from kept_%[1]s_block_refs`},
	{what: "references", rows: `select to_kind, to_id, kind from kept_%[1]s_refs`},
	{what: "nodes", rows: `select id, supertag, visibility, state, attributes, project_key, parties from kept_%[1]s_graph_nodes where state <> 'gone'`},
	// A block that a batch of an older version added, and a later version dropped, keeps its membership and its
	// parent as every removed block does, and a pass alone never wrote it.
	{what: "current tuples", rows: `select from_id, kind, to_kind, to_id from (
		select distinct on (from_id, kind, to_kind, to_id) from_id, kind, to_kind, to_id, asserted from kept_%[1]s_stated_tuples
		where to_kind <> 'value' order by from_id, kind, to_kind, to_id, seq desc) stated
		where asserted and from_id in (select node_address from kept_%[1]s_document_blocks)
		union all select from_id, kind, to_kind, to_id from (
		select distinct on (from_id, kind) from_id, kind, to_kind, to_id, asserted from kept_%[1]s_stated_tuples
		where to_kind = 'value' order by from_id, kind, seq desc) valued
		where asserted and from_id in (select node_address from kept_%[1]s_document_blocks)`},
	{what: "stored first rows", dated: true, rows: `select from_id, kind, count(*) from kept_%[1]s_graph_tuples
		where kind in ('state', 'in_document') and from_id in (select node_address from kept_%[1]s_document_blocks) group by from_id, kind`},
}

// compareIndexes compares two kept indexes of one document, and answers indexEqual or what differs.
func compareIndexes(t *testing.T, database *store.Store, one, other string, dated bool) string {
	t.Helper()
	ctx := context.Background()
	var differences []string
	for _, compared := range comparedIndexRows {
		if compared.dated && !dated {
			continue
		}
		for _, side := range [][2]string{{one, other}, {other, one}} {
			held, against := fmt.Sprintf(compared.rows, side[0]), fmt.Sprintf(compared.rows, side[1])
			var count int
			var sample *string
			if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select count(*), min(left(only_here::text, 300)) from ((`+held+`) except all (`+against+`)) only_here`).Scan(&count, &sample)
			}); err != nil {
				t.Fatalf("compare the %s of two indexes: %v", compared.what, err)
			}
			if count > 0 {
				differences = append(differences, fmt.Sprintf("%d %s only in the index %s (%s)", count, compared.what, side[0], *sample))
			}
		}
	}
	return cmp.Or(strings.Join(differences, "; "), indexEqual)
}
