package store

import (
	"fmt"
	"slices"
	"strings"
)

var graphRowSecurityRelations = []string{
	"ask_block_refs", "backlink_count_epochs", "backlink_counts", "backlink_marks", "backlink_pending",
	"block_refs", "comment_block_refs", "graph_edges", "graph_nodes", "graph_tuples", "issue_resolved",
	"message_block_refs", "priority_members", "priority_nodes", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
}

func init() {
	activateGraphRowSecurity(RowSecurityClasses)
}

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

// beforeSessionMarks copies classes for a stage that runs before session_tuple_marks exists. The function that passes a
// session's keys on would name that table, and refuse every new session until the migration that makes it.
func beforeSessionMarks(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	sessions := classes["agent_sessions"]
	sessions.sessionTuplesBefore = true
	classes["agent_sessions"] = sessions
	return classes
}

func graphStageRegistry() (RowSecurityList, []string) {
	classes, tables := beforeSessionMarks(contentFinalRegistry()), slices.Clone(graphRowSecurityRelations)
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
		Step: "graph_columns", First: "20261225204401", Other: "20261225204440",
		About:      "Nullable graph protection columns on %s precede every dependent stamper.",
		AboutOther: "Nullable graph protection and repository target columns precede every dependent stamper.",
	}
	graphPolicies = tableStage{
		Step: "graph_policy", First: "20261225204601", Other: "20261225204640",
		About:      "Graph row policies restrict %s without locking another existing table.",
		AboutOther: "Graph policies preserve endpoint protection on the other tables.",
	}
)

// RowSecurityGraphMigrations adds every graph key before stamping, and then the policies that read them. It also installs
// the stamps of the TargetOnly tables, which take no policy.
func RowSecurityGraphMigrations() ([]RowSecurityMigration, error) {
	classes, tables := graphStageRegistry()
	statements, err := rowSecurityStepSQL(beforeSessionMarks(contentFinalRegistry()), classes, tables)
	if err != nil {
		return nil, err
	}
	columns, err := classes.tableMigrations(graphColumns, statements.Columns)
	if err != nil {
		return nil, err
	}
	policies, err := classes.tableMigrations(graphPolicies, statements.Policies)
	if err != nil {
		return nil, err
	}
	return slices.Concat(columns, []RowSecurityMigration{{Name: "20261225204500_graph_row_security",
		Up: "-- Graph, workflow, priority and backlink rows retain their endpoint protection, and repository rows their targets.\n" +
			"set local lock_timeout = '500ms';\n" + triggersAtOnce(statements.Stamps)}},
		policies, []RowSecurityMigration{{Name: "20261225204641_graph_reader_columns",
			Up: "-- Named graph and repository target grants for operators follow the row policies.\nset local lock_timeout = '500ms';\n" + statements.Grants}}), nil
}

const graphSessionMarks = "20261228000100_graph_session_marks"

// RowSecurityGraphSessionMarksSQL renders the function that passes a session's keys on, which leaves the tuples of a
// session that more than 200 of them name to session_tuple_marks. It runs after the migration that makes that table.
func RowSecurityGraphSessionMarksSQL() (string, error) {
	return sessionMarksStepSQL(beforeSessionMarks(RowSecurityClasses), RowSecurityClasses,
		"-- The propagation of a session leaves the graph tuples of a busy session to its mark.\n")
}

// RowSecurityGraphSessionMarksDownSQL restores the function that stamps every tuple of a session at once.
func RowSecurityGraphSessionMarksDownSQL() (string, error) {
	return sessionMarksStepSQL(RowSecurityClasses, beforeSessionMarks(RowSecurityClasses), "")
}

func sessionMarksStepSQL(before, after RowSecurityList, header string) (string, error) {
	statements, err := rowSecurityStepSQL(before, after, nil)
	if err != nil {
		return "", err
	}
	return header + installedTrigger.ReplaceAllString(statements.Stamps, ""), nil
}

// graphInitialHeldColumns are the first columns of the busy tables among the graph's. The viewer helper of 20261225192320
// reads the priority tables, so theirs come before it.
var graphInitialHeldColumns = []struct {
	version, table string
	columns        []RowSecurityColumn
}{
	{"20261225192311", "priority_nodes", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}}},
	{"20261225192312", "priority_tuples", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_keys", "text[]"}}},
	{"20261225192313", "workflow_nodes", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}}},
	{"20261225192314", "workflow_tuples", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_keys", "text[]"}}},
	{"20261225192321", "graph_nodes", []RowSecurityColumn{{"subject_project", "text"}, {"owner", "text"}, {"subject_parties", "text[]"}, {"target_project_keys", "text[]"}, {"copied_project_keys", "text[]"}}},
	{"20261225192322", "graph_tuples", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_keys", "text[]"}, {"copied_project_keys", "text[]"}}},
	{"20261225192323", "refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_keys", "text[]"}}},
	{"20261225192324", "block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
	{"20261225192325", "ask_block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
	{"20261225192326", "comment_block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
	{"20261225192327", "message_block_refs", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},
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
	for _, entry := range graphInitialHeldColumns {
		declaration := "alter table public." + entry.table + "\n"
		if start := strings.Index(remainder, declaration); start >= 0 {
			end := strings.Index(remainder[start:], ";\n")
			if end < 0 {
				return nil, fmt.Errorf("graph key migration has no column boundary for %s", entry.table)
			}
			remainder = remainder[:start] + remainder[start+end+len(";\n"):]
		}
		additions := make([]string, len(entry.columns))
		for index, column := range entry.columns {
			additions[index] = "  add column " + column.Name + " " + column.Type
		}
		migrations = append(migrations, RowSecurityMigration{
			Name: entry.version + "_graph_endpoint_columns_" + entry.table,
			Up: fmt.Sprintf("-- Nullable graph endpoint columns on %s preserve earlier writers.\n", entry.table) +
				RowSecurityClasses.readsStopped([]string{entry.table}, declaration+strings.Join(additions, ",\n")+";\n"),
		})
	}
	migrations = append(migrations, RowSecurityMigration{Name: name,
		Up: strings.Replace(remainder, "\n", "\nset local lock_timeout = '500ms';\n", 1)})
	slices.SortFunc(migrations, func(left, right RowSecurityMigration) int { return strings.Compare(left.Name, right.Name) })
	return migrations, nil
}
