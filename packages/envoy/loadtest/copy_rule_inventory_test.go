package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func isTextBearingType(dataType, udtName string) bool {
	switch strings.ToLower(dataType) {
	case "text", "character varying", "character", "json", "jsonb", "bytea", "tsvector":
		return true
	}
	u := strings.ToLower(udtName)
	u = strings.TrimPrefix(u, "_")
	switch u {
	case "text", "varchar", "bpchar", "char", "citext", "json", "jsonb", "bytea", "tsvector":
		return true
	}
	return false
}

type schemaColumn struct {
	Table     string
	Name      string
	DataType  string
	UDTName   string
	Generated bool
}

func isUUIDType(dataType, udtName string) bool {
	if strings.EqualFold(dataType, "uuid") {
		return true
	}
	u := strings.TrimPrefix(strings.ToLower(udtName), "_")
	return u == "uuid"
}

func isKeyNamedColumn(name string) bool {
	n := strings.ToLower(name)
	return n == "key" || strings.HasSuffix(n, "_key") || strings.HasSuffix(n, "_keys")
}

func isVectorType(udtName string) bool {
	switch strings.ToLower(udtName) {
	case "vector", "halfvec", "sparsevec":
		return true
	}
	return false
}

func isGlobalTextType(udtName string) bool {
	switch strings.ToLower(udtName) {
	case "text", "varchar", "json", "jsonb", "_text", "_varchar":
		return true
	}
	return false
}

func copyRuleInventoryFailures(tables []string, colsByTable map[string][]schemaColumn, rootOf map[string]string, newest bool) []string {
	var failures []string
	tableSet := map[string]bool{}
	for _, table := range tables {
		tableSet[table] = true
		rule, ok := copyRules[table]
		if !ok {
			if _, inherited := copyRules[rootOf[table]]; !inherited {
				failures = append(failures, fmt.Sprintf("table %q has no copy rule", table))
			}
			continue
		}
		cols := colsByTable[table]
		colSet := map[string]bool{}
		for _, c := range cols {
			colSet[c.Name] = true
		}
		classified := map[string]bool{}
		addList := func(kind string, names []string, classes bool) {
			for _, n := range names {
				if newest && !colSet[n] {
					failures = append(failures, fmt.Sprintf("table %q %s names unknown column %q", table, kind, n))
				}
				if classes {
					classified[n] = true
				}
			}
		}
		for _, one := range []struct {
			kind string
			col  string
		}{{"ProjectKeyCol", rule.ProjectKeyCol}, {"IssueKeyCol", rule.IssueKeyCol}} {
			if one.col != "" {
				addList(one.kind, []string{one.col}, true)
			}
		}
		addList("KeyCols", rule.KeyCols, true)
		addList("UUIDCols", rule.UUIDCols, true)
		addList("IDCols", rule.IDCols, true)
		addList("ActorCols", rule.ActorCols, true)
		addList("TopicCols", rule.TopicCols, true)
		addList("TargetCols", rule.TargetCols, true)
		addList("EventIDCols", rule.EventIDCols, true)
		addList("TextCols", rule.TextCols, true)
		addList("MetaTextCols", rule.MetaTextCols, true)
		addList("KeptCols", slices.Sorted(maps.Keys(rule.KeptCols)), true)
		addList("RepoCols", rule.RepoCols, true)
		addList("VectorCols", rule.VectorCols, true)
		addList("PKCols", rule.PKCols, false)

		switch rule.Table {
		case copyRuleReplicate:
			for _, c := range cols {
				if isTextBearingType(c.DataType, c.UDTName) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("replicate table %q text-bearing column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
				if isUUIDType(c.DataType, c.UDTName) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("replicate table %q uuid column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
				if isKeyNamedColumn(c.Name) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("replicate table %q key-named column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
				if rule.KeptBy == "" && !c.Generated && isVectorType(c.UDTName) && !slices.Contains(rule.VectorCols, c.Name) {
					failures = append(failures, fmt.Sprintf("replicate table %q vector column %q (%s) is not in VectorCols: each replica would repeat its source's vector", table, c.Name, c.UDTName))
				}
			}
			if len(rule.TextCols) > 0 {
				if _, err := scrubWhereClause(rule); err != nil {
					failures = append(failures, fmt.Sprintf("replicate table %q holds TextCols but scrubWhereClause selects none (needs PrivateScrubWhere, ProjectKeyCol, or IssueKeyCol): %v", table, err))
				}
			}
		case copyRuleGlobal:
			for _, c := range cols {
				if isGlobalTextType(c.UDTName) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("global table %q text column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
			}
		case copyRuleCache:
		case copyRuleOmit:
			if strings.TrimSpace(rule.Why) == "" {
				failures = append(failures, fmt.Sprintf("omit table %q has empty Why", table))
			}
		case copyRuleOwed:
			var names []string
			for _, c := range cols {
				names = append(names, c.Name)
			}
			if !slices.Equal(slices.Sorted(slices.Values(names)), []string{"enqueued_at", "id", "kind"}) {
				failures = append(failures, fmt.Sprintf("owed table %q holds columns %v, and the copy saves and writes back an owed queue's kind, id and enqueued_at alone", table, names))
			}
		default:
			failures = append(failures, fmt.Sprintf("table %q has unknown rule kind %q", table, rule.Table))
		}
	}

	var extra []string
	for table := range copyRules {
		if newest && !tableSet[table] {
			extra = append(extra, table)
		}
	}
	slices.Sort(extra)
	for _, table := range extra {
		failures = append(failures, fmt.Sprintf("copyRules names %q which is not a base table in public", table))
	}
	return failures
}
func requireCopyRulesFitTheSchema(t *testing.T, database *store.Store, newest bool) {
	t.Helper()
	ctx := context.Background()

	tableRows, err := database.Pool.Query(ctx, `
		select table_name
		from information_schema.tables
		where table_schema = 'public' and table_type = 'BASE TABLE'
		order by table_name
	`)
	if err != nil {
		t.Fatalf("list public base tables: %v", err)
	}
	defer tableRows.Close()
	var tables []string
	for tableRows.Next() {
		var name string
		if err := tableRows.Scan(&name); err != nil {
			t.Fatalf("scan table_name: %v", err)
		}
		tables = append(tables, name)
	}
	if err := tableRows.Err(); err != nil {
		t.Fatalf("iterate public base tables: %v", err)
	}

	colRows, err := database.Pool.Query(ctx, `
		select table_name, column_name, data_type, udt_name, is_generated = 'ALWAYS'
		from information_schema.columns
		where table_schema = 'public'
		order by table_name, ordinal_position
	`)
	if err != nil {
		t.Fatalf("list public columns: %v", err)
	}
	defer colRows.Close()
	colsByTable := map[string][]schemaColumn{}
	for colRows.Next() {
		var c schemaColumn
		if err := colRows.Scan(&c.Table, &c.Name, &c.DataType, &c.UDTName, &c.Generated); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		colsByTable[c.Table] = append(colsByTable[c.Table], c)
	}
	if err := colRows.Err(); err != nil {
		t.Fatalf("iterate public columns: %v", err)
	}

	rootOf := map[string]string{}
	rootRows, err := database.Pool.Query(ctx, `
		select c.relname::text, root.relname::text
		from pg_class c
		join pg_class root on root.oid = pg_partition_root(c.oid)
		where c.relnamespace = 'public'::regnamespace and c.relispartition
	`)
	if err != nil {
		t.Fatalf("list public partitions: %v", err)
	}
	var partition, root string
	if _, err := pgx.ForEachRow(rootRows, []any{&partition, &root}, func() error {
		rootOf[partition] = root
		return nil
	}); err != nil {
		t.Fatalf("list public partitions: %v", err)
	}

	failures := copyRuleInventoryFailures(tables, colsByTable, rootOf, newest)

	if len(failures) > 0 {
		t.Fatalf("copy rule inventory failures (%d):\n%s", len(failures), strings.Join(failures, "\n"))
	}
}
