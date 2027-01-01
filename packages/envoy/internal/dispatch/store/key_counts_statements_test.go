//go:build testhooks

package store

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
	pgquery "github.com/wasilibs/go-pgquery"
)

// keepsColumn says whether value is the column name of the row that a statement changes, which goes by one of the names of.
func keepsColumn(value any, name string, of ...string) bool {
	node, _ := value.(map[string]any)
	column, _ := node["ColumnRef"].(map[string]any)
	fields, _ := column["fields"].([]any)
	var parts []string
	for _, field := range fields {
		text, _ := field.(map[string]any)["String"].(map[string]any)
		part, _ := text["sval"].(string)
		parts = append(parts, part)
	}
	return len(parts) == 1 && parts[0] == name || len(parts) == 2 && parts[1] == name && slices.Contains(of, parts[0])
}

// setColumns adds the columns that an UPDATE, a MERGE or an INSERT ... ON CONFLICT DO UPDATE anywhere in node sets to another
// value than their own, by table.
func setColumns(node any, set map[string]map[string]bool) {
	switch node := node.(type) {
	case []any:
		for _, part := range node {
			setColumns(part, set)
		}
	case map[string]any:
		if relation, ok := node["relation"].(map[string]any); ok {
			lists := []any{node["targetList"]}
			if conflict, ok := node["onConflictClause"].(map[string]any); ok {
				lists = append(lists, conflict["targetList"])
			}
			clauses, _ := node["mergeWhenClauses"].([]any)
			for _, clause := range clauses {
				if when, ok := clause.(map[string]any)["MergeWhenClause"].(map[string]any); ok && when["commandType"] == "CMD_UPDATE" {
					lists = append(lists, when["targetList"])
				}
			}
			table, _ := relation["relname"].(string)
			alias, _ := relation["alias"].(map[string]any)
			called, _ := alias["aliasname"].(string)
			for _, list := range lists {
				targets, _ := list.([]any)
				for _, target := range targets {
					column, _ := target.(map[string]any)["ResTarget"].(map[string]any)
					if name, _ := column["name"].(string); name != "" && !keepsColumn(column["val"], name, table, called) {
						if set[table] == nil {
							set[table] = map[string]bool{}
						}
						set[table][name] = true
					}
				}
			}
		}
		for _, part := range node {
			setColumns(part, set)
		}
	}
}

func setBy(t *testing.T, statement string, set map[string]map[string]bool) {
	t.Helper()
	parsed, err := pgquery.ParseToJSON(statement)
	if err != nil {
		t.Fatalf("parse %.200q: %v", statement, err)
	}
	var tree any
	if err := json.Unmarshal([]byte(parsed), &tree); err != nil {
		t.Fatal(err)
	}
	setColumns(tree, set)
}

func TestSetColumnsReadsEachWayToChangeAColumn(t *testing.T) {
	t.Parallel()
	for statement, want := range map[string][]string{
		"update things set kind = $1, note = $2 where id = $3":                                                 {"kind", "note"},
		"insert into things (id, note) values ($1, $2)":                                                        nil,
		"insert into things (id, note) values ($1, $2) on conflict (id) do update set id = excluded.id":        {"id"},
		"insert into things (id) values ($1) on conflict (id) do update set id = things.id returning id":       nil,
		"update things t set id = t.id, note = others.note from others where others.id = t.id":                 {"note"},
		"update things t set id = others.id from others where others.note = t.note":                            {"id"},
		"with moved as (update things set id = $1 returning 1) select count(*) from moved":                     {"id"},
		"merge into things using others o on o.id = things.id when matched then update set kind = o.kind":      {"kind"},
		"merge into things using others o on o.id = things.id when not matched then insert (id) values (o.id)": nil,
	} {
		set := map[string]map[string]bool{}
		setBy(t, statement, set)
		if got := slices.Sorted(maps.Keys(set["things"])); !slices.Equal(got, want) {
			t.Errorf("%q sets %q, want %q", statement, got, want)
		}
	}
}

// TestNoSentStatementChangesTheKeyThatTheCountWalksBy: the count walks a table by its key and misses a row whose key moves
// behind it. A table that this test names goes on keyCountKeysThatChange, once it is small enough to be read in one statement.
func TestNoSentStatementChangesTheKeyThatTheCountWalksBy(t *testing.T) {
	t.Parallel()
	file, err := os.Open("testdata/classof_sent.tsv.zst")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sent, err := zstd.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer sent.Close()
	r := csv.NewReader(sent)
	r.Comma, r.Comment = '\t', '#'
	set := map[string]map[string]bool{}
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if row[1] == "Write" && strings.Contains(strings.ToLower(row[0]), "update") {
			setBy(t, row[0], set)
		}
	}

	database := openTestStore(t)
	type cascade struct {
		Child, Parent string
		Own, Theirs   []string
	}
	rows, err := database.Pool.Query(t.Context(), `select c.conrelid::regclass::text, c.confrelid::regclass::text,
			array(select a.attname::text from unnest(c.conkey) with ordinality k (attnum, place) join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.attnum order by k.place),
			array(select a.attname::text from unnest(c.confkey) with ordinality k (attnum, place) join pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.attnum order by k.place)
		from pg_constraint c where c.contype = 'f' and c.confupdtype <> 'a' and c.confupdtype <> 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	cascades, err := pgx.CollectRows(rows, pgx.RowToStructByPos[cascade])
	if err != nil {
		t.Fatal(err)
	}
	for passed := true; passed; {
		passed = false
		for _, c := range cascades {
			for index, theirs := range c.Theirs {
				if set[c.Parent][theirs] && !set[c.Child][c.Own[index]] {
					if set[c.Child] == nil {
						set[c.Child] = map[string]bool{}
					}
					set[c.Child][c.Own[index]], passed = true, true
				}
			}
		}
	}

	conn := keyCountConn(t, database)
	for _, table := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if entry := RowSecurityClasses[table]; !entry.Keyed() || entry.View || entry.PartitionOf != "" {
			continue
		}
		key, err := new(KeyCount).uniqueKey(t.Context(), conn, table)
		if err != nil {
			t.Fatal(err)
		}
		changes := slices.ContainsFunc(key, func(column keyCountColumn) bool { return set[table][column.Name] })
		if listed := slices.Contains(keyCountKeysThatChange, table); changes && !listed {
			t.Errorf("a statement that the server sends changes the key %v of %s: put it on keyCountKeysThatChange if one statement can read it whole", key, table)
		} else if listed && !changes {
			t.Errorf("%s is on keyCountKeysThatChange, and no statement that the server sends changes its key %v: take it off", table, key)
		}
	}
}
