package store

import (
	"fmt"
	"io/fs"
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

// projectOfAgent is the project of the credential with which the agent that a tuple names did what the tuple says. An answer
// hides such an agent from a reader who does not see that project (contracts.RedactDispatchActors), also where the agent's
// session itself is no secret. A retraction stays readable, or its reader takes the older statement for the current one.
var projectOfAgent = rowOf("projects", `t.asserted and t.to_kind = 'session' and t.kind in ('answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')
		and t.who ->> 'id' = t.to_id and p.key = t.who ->> 'project'`)

func activateGraphRowSecurity(classes RowSecurityList) {
	for _, name := range graphRowSecurityRelations {
		table, found := classes[name]
		if !found {
			panic("graph relation has no canonical row-security class: " + name)
		}
		table.Unkeyed, table.Activated = false, true
		if name == "graph_tuples" {
			table.Targets = append(slices.Clone(table.Targets), projectOfAgent)
		}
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
func leftToContentStages(files fs.FS, stage, sql string) (string, error) {
	_, _, texts := createdObjects(sql)
	for _, above := range contentStagesAbove {
		if above < stage {
			continue
		}
		content, err := fs.ReadFile(files, "migrations/"+above+".up.sql")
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

// stageStamps renders the stamps that stage changes. ahead is the version of the file of their functions.
func stageStamps(files fs.FS, ahead, stage, about, stamps string) ([]RowSecurityMigration, error) {
	stamps, err := leftToContentStages(files, stage, stamps)
	if err != nil {
		return nil, err
	}
	if stamps, err = changedStamps(files, ahead, stamps); err != nil {
		return nil, err
	}
	_, step, _ := strings.Cut(stage, "_")
	return stampMigrations(ahead+"_"+step+"_functions", stage, "-- "+about+"\nset local lock_timeout = '500ms';\n", stamps, ""), nil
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

var (
	graphColumns = tableStage{
		Step: "graph_columns", First: "20261225192321", Other: "20261225192340", Wait: "3s",
		About:      "%s stores the projects and the owner of both its ends.",
		AboutOther: "These rows of the graph store the project of their issue.",
	}
	graphPolicies = tableStage{
		Step: "graph_policy", First: "20261225204601", Other: "20261225204640", Wait: "3s",
		About:      "A request reads a row of %s where it may read both its ends.",
		AboutOther: "A request reads a row of these tables where it may read what the row is about.",
	}
)

// RowSecurityGraphMigrations adds every graph key before the stamps, and the policies after them. It also installs the
// stamps of the TargetOnly tables, whose columns RowSecurityRepositoryColumnMigrations adds and which take no policy here.
func RowSecurityGraphMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityGraphMigrations(migrationFiles)
}

func rowSecurityGraphMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	classes, tables := graphStageRegistry()
	statements, err := rowSecuritySQL(classes, tables)
	if err != nil {
		return nil, err
	}
	columns := map[string]string{}
	for _, name := range graphRowSecurityRelations {
		columns[name] = statements.Columns[name]
	}
	// Migration 20261225204501 restates the view graph_edges with the rights of its reader.
	delete(statements.Policies, "graph_edges")
	added, err := classes.tableMigrations(graphColumns, columns)
	if err != nil {
		return nil, err
	}
	stamps, err := stageStamps(files, "20261225204459", graphRowSecurity,
		"Graph, workflow, priority and backlink rows retain their endpoint protection, and repository rows their targets.", statements.Stamps)
	if err != nil {
		return nil, err
	}
	policies, err := classes.tableMigrations(graphPolicies, statements.Policies)
	if err != nil {
		return nil, err
	}
	migrations := slices.Concat(added, stamps, policies, []RowSecurityMigration{{
		Name: "20261225204641_graph_reader_columns",
		Up:   "-- Named graph and repository target grants for operators follow the row policies.\nset local lock_timeout = '500ms';\n" + statements.Grants,
	}})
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
