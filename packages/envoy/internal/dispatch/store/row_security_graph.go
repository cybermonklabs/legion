package store

import (
	"fmt"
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

// RowSecurityGraphMigrations adds every graph key and the policies that read them. Until the joined stage installs the
// stamps, a row holds no keys, which leaves it to full members.
func RowSecurityGraphMigrations() ([]RowSecurityMigration, error) {
	classes, tables := graphStageRegistry()
	statements, err := rowSecuritySQL(classes, tables)
	if err != nil {
		return nil, err
	}
	columns := map[string]string{}
	for _, name := range graphRowSecurityRelations {
		columns[name] = statements.Columns[name]
	}
	// Migration 20261227055638 restates the view graph_edges with the rights of its reader.
	delete(statements.Policies, "graph_edges")
	added, err := classes.tableMigrations(graphColumns, columns)
	if err != nil {
		return nil, err
	}
	policies, err := classes.tableMigrations(graphPolicies, statements.Policies)
	if err != nil {
		return nil, err
	}
	migrations := slices.Concat(added, policies, []RowSecurityMigration{{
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
