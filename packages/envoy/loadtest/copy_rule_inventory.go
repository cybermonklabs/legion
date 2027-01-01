package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func copyCatalogRuleFailures(ctx context.Context, pool *store.Pool, newest bool) ([]string, error) {
	rows, err := pool.Query(ctx, `select c.relname::text, coalesce(root.relname::text, ''),
		coalesce(a.attname::text, ''), coalesce(format_type(coalesce(bt.oid, t.oid), a.atttypmod), ''),
		coalesce(case when 'e' in (bt.typtype, t.typtype, el.typtype) then 'enum' else coalesce(bt.typname, t.typname)::text end, ''),
		coalesce(a.attgenerated <> '', false),
		coalesce(coalesce(bt.typname, t.typname) in ('int8', '_int8')
			and coalesce(pg_get_serial_sequence(format('public.%I', c.relname), a.attname), 'public.events_id_seq') = 'public.events_id_seq'
			and not exists (select from pg_constraint f where f.contype = 'f' and f.conrelid = c.oid and a.attnum = any(f.conkey)
				and f.confrelid::regclass::text <> 'events'), false)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_class root on c.relispartition and root.oid = pg_partition_root(c.oid)
		left join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		left join pg_type t on t.oid = a.atttypid
		left join pg_type bt on t.typtype = 'd' and bt.oid = t.typbasetype
		left join pg_type el on el.oid = coalesce(bt.typelem, t.typelem) and coalesce(bt.typcategory, t.typcategory) = 'A'
		where n.nspname = 'public' and c.relkind in ('r', 'p') and c.relname <> all($1::text[])
		order by c.relname, a.attnum`, copyOwnTables)
	if err != nil {
		return nil, fmt.Errorf("read the live copy rule catalog: %w", err)
	}
	var tables []string
	columns := map[string][]schemaColumn{}
	parents := map[string]string{}
	var column schemaColumn
	var parent string
	if _, err := pgx.ForEachRow(rows, []any{&column.Table, &parent, &column.Name, &column.DataType, &column.UDTName, &column.Generated, &column.EventSized}, func() error {
		if _, seen := parents[column.Table]; !seen {
			tables = append(tables, column.Table)
		}
		if column.Name != "" {
			columns[column.Table] = append(columns[column.Table], column)
		}
		parents[column.Table] = parent
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the live copy rule catalog: %w", err)
	}
	return copyRuleInventoryFailures(tables, columns, parents, newest), nil
}

var copyWordlessTypes = []string{
	"bigint", "bit", "bit varying", "bool", "boolean", "date", "double precision", "enum", "float4", "float8", "halfvec", "int2", "int4", "int8", "integer",
	"interval", "numeric", "oid", "pg_snapshot", "real", "smallint", "sparsevec", "time", "timestamp", "timestamp with time zone", "timestamptz", "uuid",
	"varbit", "vector", "xid", "xid8",
}

func isTextBearingType(dataType, udtName string) bool {
	return !slices.ContainsFunc([]string{dataType, strings.TrimPrefix(udtName, "_")}, func(name string) bool {
		return slices.Contains(copyWordlessTypes, strings.ToLower(name))
	})
}

type schemaColumn struct {
	Table      string
	Name       string
	DataType   string
	UDTName    string
	Generated  bool
	EventSized bool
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
		addList("EventBoundaryCols", rule.EventBoundaryCols, true)
		addList("TextCols", rule.TextCols, true)
		addList("MetaTextCols", rule.MetaTextCols, true)
		addList("KeptCols", slices.Sorted(maps.Keys(rule.KeptCols)), true)
		addList("RepoCols", rule.RepoCols, true)
		addList("VectorCols", rule.VectorCols, true)
		addList("PKCols", rule.PKCols, false)
		for _, c := range cols {
			if slices.Contains(rule.EventBoundaryCols, c.Name) && c.DataType != "bigint" {
				failures = append(failures, fmt.Sprintf("table %q EventBoundaryCols column %q is %s, and the multiply maps a bigint alone", table, c.Name, c.DataType))
			}
		}
		for _, column := range copyEmptyOf(table) {
			if classified[column] {
				failures = append(failures, fmt.Sprintf("table %q column %q has a class, and copyEmptyColumns expects no value in it", table, column))
			}
		}
		addList("copyEmptyColumns", copyEmptyOf(table), true)
		failures = append(failures, newTableFailures(table, cols)...)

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
				if _, stated := rule.NoEventIDCols[c.Name]; c.EventSized && !stated && !slices.Contains(rule.EventIDCols, c.Name) && !slices.Contains(rule.EventBoundaryCols, c.Name) {
					failures = append(failures, fmt.Sprintf("replicate table %q int8 column %q (%s/%s) is not classified: each replica would keep its source's event", table, c.Name, c.DataType, c.UDTName))
				}
			}
			if len(rule.TextCols) > 0 {
				if _, err := scrubWhereClause(rule); err != nil {
					failures = append(failures, fmt.Sprintf("replicate table %q holds TextCols but scrubWhereClause selects none (needs PrivateScrubWhere, ProjectKeyCol, or IssueKeyCol): %v", table, err))
				}
			}
		case copyRuleGlobal:
			for _, c := range cols {
				if isTextBearingType(c.DataType, c.UDTName) && !classified[c.Name] {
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
	for table, rule := range copyRules {
		if _, added := copyNewTables[table]; newest && !tableSet[table] && !added && rule.DroppedBy == "" {
			extra = append(extra, table)
		}
	}
	for _, empty := range copyEmptyColumns {
		for _, table := range empty.tables {
			if newest && !tableSet[table] {
				failures = append(failures, fmt.Sprintf("copyEmptyColumns names %q which is not a base table in public", table))
			}
		}
	}
	slices.Sort(extra)
	for _, table := range extra {
		failures = append(failures, fmt.Sprintf("copyRules names %q which is not a base table in public", table))
	}
	return failures
}
