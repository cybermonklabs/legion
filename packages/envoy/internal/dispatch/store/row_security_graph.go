package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var graphRowSecurityRelations = []string{
	"ask_block_refs", "backlink_count_epochs", "backlink_counts", "backlink_marks", "backlink_pending",
	"block_refs", "comment_block_refs", "graph_edges", "graph_nodes", "graph_tuples", "issue_resolved",
	"message_block_refs", "priority_members", "priority_nodes", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
}

func init() {
	activateGraphRowSecurity(RowSecurityClasses)
}

const graphRowSecurity = "20261225204500_graph_row_security"

func activateGraphRowSecurity(classes RowSecurityList) {
	for _, name := range graphRowSecurityRelations {
		table, found := classes[name]
		if !found {
			panic("graph relation has no canonical row-security class: " + name)
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
}

func graphStageRegistry() (RowSecurityList, []string) {
	classes, tables := beforeSessionTuples(contentSQLRegistry()), slices.Clone(graphRowSecurityRelations)
	activateGraphRowSecurity(classes)
	for name, table := range contentMigrationRegistry {
		if table.TargetOnly {
			staged := classes[name]
			staged.TargetOnly = true
			classes[name] = staged
			tables = append(tables, name)
		}
	}
	return classes, tables
}

// contentStagesAbove are the content stages that follow the first graph stage in version order.
var contentStagesAbove = []string{
	"20261226000502_retained_document_revisions", "20261226000503_retained_search_maintenance",
	"20261226000504_issue_sessions_parent", "20261227043000_session_tuple_marks",
}

// leftToContentStages leaves out of the SQL of stage each function and trigger that a content stage above it creates
// again. A database that took the content stages first would otherwise keep other functions than one that took them in
// version order, and the rollback of a content stage could not restore what stood before it. The joined stage installs
// these functions with the sources of every surface.
func leftToContentStages(stage, sql string) (string, error) {
	_, _, texts := createdObjects(sql)
	for _, above := range contentStagesAbove {
		if above < stage {
			continue
		}
		content, err := migrationFiles.ReadFile("migrations/" + above + ".up.sql")
		if err != nil {
			return "", err
		}
		_, names, _ := createdObjects(string(content))
		for _, name := range names {
			sql = strings.Replace(sql, texts[name], "", 1)
		}
	}
	return sql, nil
}

// RowSecurityGraphSQL renders every graph stage in migration order.
func RowSecurityGraphSQL() (string, error) {
	migrations, err := RowSecurityGraphMigrations()
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	for _, migration := range migrations {
		sql.WriteString(migration.Up)
	}
	return sql.String(), nil
}

// RowSecurityGraphMigrations adds every graph key before stamping and isolates held-table policies. It also installs the
// stamps of the TargetOnly tables, which take no policy.
func RowSecurityGraphMigrations() ([]RowSecurityMigration, error) {
	statements, err := rowSecuritySQL(graphStageRegistry())
	if err != nil {
		return nil, err
	}
	var migrations []RowSecurityMigration
	add := func(name, description, table, sql string) {
		if sql == "" {
			return
		}
		var up strings.Builder
		fmt.Fprintf(&up, "-- %s\nset local lock_timeout = '500ms';\n", description)
		if table != "" {
			fmt.Fprintf(&up, "lock table only %s in access exclusive mode nowait;\n", pgx.Identifier{"public", table}.Sanitize())
		}
		up.WriteString(sql)
		migrations = append(migrations, RowSecurityMigration{Name: name, Up: up.String()})
	}
	isolate := func(parts map[string]string, columns bool) {
		for index, table := range liveIsolatedTables {
			sql, found := parts[table]
			if !found {
				continue
			}
			name := fmt.Sprintf("202612252046%02d_graph_policy_%s", index+1, table)
			description := "Graph row policies lock only " + table + "."
			if columns {
				name = fmt.Sprintf("202612252044%02d_graph_columns_%s", index+1, table)
				description = "Nullable graph protection columns on " + table + " precede every dependent stamper."
			}
			add(name, description, table, sql)
			delete(parts, table)
		}
	}
	isolate(statements.Columns, true)
	var remaining strings.Builder
	for _, table := range slices.Sorted(maps.Keys(statements.Columns)) {
		remaining.WriteString(statements.Columns[table])
	}
	add("20261225204440_graph_columns_other", "Nullable graph protection and repository target columns precede every dependent stamper.", "", remaining.String())
	stamps, err := leftToContentStages(graphRowSecurity, statements.Stamps)
	if err != nil {
		return nil, err
	}
	add(graphRowSecurity, "Graph, workflow, priority and backlink rows retain their endpoint protection, and repository rows their targets.", "", stamps)
	isolate(statements.Policies, false)
	remaining.Reset()
	for _, table := range slices.Sorted(maps.Keys(statements.Policies)) {
		remaining.WriteString(statements.Policies[table])
	}
	add("20261225204640_graph_policy_other", "Graph policies preserve endpoint protection on non-held tables.", "", remaining.String())
	add("20261225204641_graph_reader_columns", "Named graph and repository target grants for operators follow the row policies.", "", statements.Grants)
	slices.SortFunc(migrations, func(left, right RowSecurityMigration) int { return strings.Compare(left.Name, right.Name) })
	return migrations, nil
}

var graphInitialHeldColumns = []struct {
	table   string
	columns []RowSecurityColumn
}{
	{"graph_nodes", []RowSecurityColumn{{"subject_project", "text"}, {"owner", "text"}, {"subject_parties", "text[]"}, {"target_project_keys", "text[]"}, {"copied_project_keys", "text[]"}}},
	{"graph_tuples", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_keys", "text[]"}, {"copied_project_keys", "text[]"}}},
	{"refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_keys", "text[]"}}},
	{"block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
	{"ask_block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
	{"comment_block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
	{"message_block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
}

// RowSecurityGraphKeyMigrations isolates the graph columns needed by the earlier viewer helper.
func RowSecurityGraphKeyMigrations() ([]RowSecurityMigration, error) {
	const name = "20261225192320_graph_relationship_keys"
	source, err := migrationFiles.ReadFile("migrations/" + name + ".up.sql")
	if err != nil {
		return nil, err
	}
	remainder := strings.ReplaceAll(string(source), "set local lock_timeout = '500ms';\n", "")
	migrations := make([]RowSecurityMigration, 0, len(graphInitialHeldColumns)+1)
	for index, entry := range graphInitialHeldColumns {
		declaration := "alter table public." + entry.table + "\n"
		if start := strings.Index(remainder, declaration); start >= 0 {
			end := strings.Index(remainder[start:], ";")
			if end < 0 {
				return nil, fmt.Errorf("graph key migration has no column boundary for %s", entry.table)
			}
			remainder = remainder[:start] + remainder[start+end+1:]
		}
		var sql strings.Builder
		fmt.Fprintf(&sql, "-- Nullable graph endpoint columns on %s preserve earlier writers.\nset local lock_timeout = '500ms';\nlock table only public.%s in access exclusive mode nowait;\nalter table public.%s\n", entry.table, entry.table, entry.table)
		for columnIndex, column := range entry.columns {
			if columnIndex != 0 {
				sql.WriteString(",\n")
			}
			fmt.Fprintf(&sql, "  add column %s %s", column.Name, column.Type)
		}
		sql.WriteString(";\n")
		migrations = append(migrations, RowSecurityMigration{
			Name: fmt.Sprintf("202612251923%02d_graph_endpoint_columns_%s", index+21, entry.table),
			Up:   sql.String(),
		})
	}
	migrations = append(migrations, RowSecurityMigration{Name: name,
		Up: strings.Replace(remainder, "\n", "\nset local lock_timeout = '500ms';\n", 1)})
	slices.SortFunc(migrations, func(left, right RowSecurityMigration) int { return strings.Compare(left.Name, right.Name) })
	return migrations, nil
}

// RowSecurityReaderGrantsSQL grants the stored protection columns to an existing read role without changing row policies.
func RowSecurityReaderGrantsSQL(classes RowSecurityList, tables []string) (string, error) {
	names := slices.Clone(tables)
	slices.Sort(names)
	names = slices.Compact(names)
	var grants strings.Builder
	for _, name := range names {
		table, found := classes[name]
		if !found {
			return "", fmt.Errorf("row security: unknown table %q", name)
		}
		if len(table.CustomKeyColumns) != 0 {
			return "", fmt.Errorf("row security: %s has a specialized stamper", name)
		}
		if table.View || !table.Keyed() || table.PartitionOf != "" {
			continue
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		grants.WriteString("    grant select (")
		for index, column := range rowSecurityStoredColumns(classes, name) {
			if index != 0 {
				grants.WriteString(", ")
			}
			grants.WriteString(pgx.Identifier{column.Name}.Sanitize())
		}
		fmt.Fprintf(&grants, ") on %s to dispatch_reader;\n", relation)
	}
	if grants.Len() == 0 {
		return "", nil
	}
	return "do $$\nbegin\n  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then\n" +
		grants.String() + "  end if;\nend\n$$;\n", nil
}
