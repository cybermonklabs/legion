package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const heldIDDepth = 2

type heldIDSchema struct {
	projectCols, issueCols map[string][]string
	fks                    map[string][]copyForeignKey
	parted                 map[string]bool
	nodes                  map[string]string
}

func readHeldIDSchema(ctx context.Context, pool *store.Pool) (*heldIDSchema, error) {
	s := &heldIDSchema{projectCols: map[string][]string{}, issueCols: map[string][]string{}, fks: map[string][]copyForeignKey{}, parted: map[string]bool{}, nodes: nodeTuples()}
	rows, err := pool.Query(ctx, `
		select c.conrelid::regclass::text, c.confrelid::regclass::text,
			array_agg(a.attname::text order by k.ord), array_agg(af.attname::text order by k.ord)
		from pg_constraint c
		cross join lateral unnest(c.conkey, c.confkey) with ordinality as k(col, fcol, ord)
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.col
		join pg_attribute af on af.attrelid = c.confrelid and af.attnum = k.fcol
		where c.contype = 'f' and c.connamespace = 'public'::regnamespace
		group by c.oid, c.conrelid, c.confrelid
		order by 1, 2, 3`)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	var f copyForeignKey
	if _, err := pgx.ForEachRow(rows, []any{&f.table, &f.ref, &f.cols, &f.refs}, func() error {
		s.fks[f.table] = append(s.fks[f.table], f)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	rows, err = pool.Query(ctx, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relispartition`)
	if err != nil {
		return nil, fmt.Errorf("read the partitions: %w", err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the partitions: %w", err)
	}
	for _, p := range parts {
		s.parted[p] = true
	}
	rows, err = pool.Query(ctx, `select table_name::text, column_name::text from information_schema.columns
		where table_schema = 'public' and column_name in ('project', 'project_key', 'issue_key') order by 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("read the owner columns: %w", err)
	}
	add := func(cols map[string][]string, table, column string) {
		if column != "" && !s.parted[table] && !slices.Contains(cols[table], column) {
			cols[table] = append(cols[table], column)
		}
	}
	var table, column string
	if _, err := pgx.ForEachRow(rows, []any{&table, &column}, func() error {
		if column == "issue_key" {
			add(s.issueCols, table, column)
		} else {
			add(s.projectCols, table, column)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the owner columns: %w", err)
	}
	for table, rule := range copyRules {
		add(s.projectCols, table, rule.ProjectKeyCol)
		add(s.issueCols, table, rule.IssueKeyCol)
	}
	add(s.projectCols, "projects", "key")
	return s, nil
}
func (s *heldIDSchema) holdsPrivateRows(table string, seen map[string]bool) bool {
	if len(s.projectCols[table])+len(s.issueCols[table]) > 0 || s.nodes[table] != "" || copyRules[table].ValueTuplesOf != "" {
		return true
	}
	if seen[table] {
		return false
	}
	seen = withTable(seen, table)
	for _, f := range s.fks[table] {
		if f.ref != table && s.holdsPrivateRows(f.ref, seen) {
			return true
		}
	}
	return false
}
func (s *heldIDSchema) private(table, alias string, depth int, seen map[string]bool) string {
	seen = withTable(seen, table)
	var privates []string
	if rule := copyRules[table]; depth == 0 && alias == "t" && strings.TrimSpace(rule.PrivateScrubWhere) != "" {
		privates = append(privates, "("+rule.PrivateScrubWhere+")")
	}
	for _, col := range s.projectCols[table] {
		privates = append(privates, alias+"."+quoteIdent(col)+" = any($1::text[])")
	}
	for _, col := range s.issueCols[table] {
		c, i := alias+"."+quoteIdent(col), fmt.Sprintf("i%d", depth)
		privates = append(privates, fmt.Sprintf(`exists (select 1 from issues %[1]s where %[1]s.key = %[2]s and (%[1]s.project_key = any($1::text[])
			or exists (select 1 from graph_nodes gi where gi.kind = 'issue' and gi.id = %[1]s.key and gi.visibility = 'author')))`, i, c))
	}
	if tuples, ok := s.nodes[table]; ok {
		privates = append(privates, fmt.Sprintf("exists (select 1 from %s n where n.kind = %s.kind and n.id = %s.id and %s)",
			quoteIdent(table), alias, alias, privateNodeWhere(tuples, slices.Contains(s.projectCols[table], "project_key"))))
	}
	if nodes := copyRules[table].ValueTuplesOf; nodes != "" && !seen[nodes] && depth < heldIDDepth {
		node := fmt.Sprintf("n%d", depth)
		privates = append(privates, fmt.Sprintf("exists (select 1 from %[1]s %[2]s where %[2]s.kind = %[3]s.from_kind and %[2]s.id = %[3]s.from_id and %[4]s)",
			quoteIdent(nodes), node, alias, s.private(nodes, node, depth+1, seen)))
	}
	if depth < heldIDDepth {
		for i, f := range s.fks[table] {
			if seen[f.ref] || !s.holdsPrivateRows(f.ref, nil) {
				continue
			}
			parent := fmt.Sprintf("p%d_%d", depth, i)
			on := make([]string, len(f.cols))
			for j := range f.cols {
				on[j] = fmt.Sprintf("%s.%s = %s.%s", parent, quoteIdent(f.refs[j]), alias, quoteIdent(f.cols[j]))
			}
			privates = append(privates, fmt.Sprintf("exists (select 1 from %s %s where %s and %s)",
				quoteIdent(f.ref), parent, strings.Join(on, " and "), s.private(f.ref, parent, depth+1, seen)))
		}
	}
	if len(privates) == 0 {
		return "false"
	}
	return "(" + strings.Join(privates, " or ") + ")"
}
func heldIDTables(s *heldIDSchema, byTable map[string][]copyRepoColumn) []copyIDTable {
	var out []copyIDTable
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		if s.parted[table] {
			continue
		}
		rule := copyRules[table]
		var cols []copyRepoColumn
		for _, c := range byTable[table] {
			if _, kept := rule.KeptCols[c.name]; !copyBranchColumn(table, c.name) && (kept || slices.Contains(rule.TextCols, c.name) || slices.Contains(rule.RepoCols, c.name) ||
				(c.typ == "bytea" && slices.Contains(rule.MetaTextCols, c.name))) {
				continue
			}
			cols = append(cols, c)
		}
		if len(cols) == 0 {
			continue
		}
		t := copyIDTable{name: table, columns: cols, holds: s.holdsPrivateRows(table, nil)}
		if t.holds {
			t.private = s.private(table, "t", 0, nil)
			t.public = "not coalesce(" + t.private + ", false)"
		}
		out = append(out, t)
	}
	return out
}

type loginCountTable struct {
	Name                     string
	Logins                   string
	OneReader                bool
	HeldHolds, JoinedHolds   bool
	HeldPrivate, JoinPrivate string
}

func TestPrintTheLoginCountText(t *testing.T) {
	ctx := t.Context()
	database := storetest.OpenFrom(t, "the schema of Dispatch 58.2.1", func(databaseURL string) error {
		file, err := os.Open("testdata/person-answers/zz-0840161.sql.gz")
		if err != nil {
			return err
		}
		defer file.Close()
		reader, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		defer reader.Close()
		statements, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		_, err = conn.Exec(ctx, string(statements), pgx.QueryExecModeSimpleProtocol)
		return err
	})
	byTable, err := keptTextColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	joined, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	held, err := readHeldIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	var out []loginCountTable
	old := heldIDTables(held, byTable)
	for i, table := range copyIDTables(joined, byTable) {
		if old[i].name != table.name {
			t.Fatalf("table %d is %s on one line and %s on the other", i, table.name, old[i].name)
		}
		out = append(out, loginCountTable{Name: table.name, Logins: table.logins(), OneReader: copyOneReader[table.name],
			HeldHolds: old[i].holds, JoinedHolds: table.holds, HeldPrivate: old[i].private, JoinPrivate: table.private})
	}
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if err := json.NewEncoder(writer).Encode(map[string]any{"tables": out, "version": copyIDNoWord.String()}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	text := base64.StdEncoding.EncodeToString(packed.Bytes())
	var lines []string
	for part := range slices.Chunk([]byte(text), 1000) {
		lines = append(lines, "COUNTTEXT "+string(part))
	}
	t.Errorf("%d tables, %d bytes\n%s", len(out), len(text), strings.Join(lines, "\n"))
}
