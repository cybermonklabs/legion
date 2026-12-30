package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var workflowStepTables = []string{"workflow_step_counts", "workflow_step_groups", "workflow_step_order"}

func init() {
	for _, name := range append(slices.Clone(workflowStepTables), "workflow_step_fill") {
		table := RowSecurityClasses[name]
		table.Unkeyed, table.Activated = false, true
		RowSecurityClasses[name] = table
	}
}

var workflowStepColumns = tableStage{
	Step: "workflow_step_columns", First: "20261229231501", Other: "20261229231500", Wait: "3s",
	About:      "The %s workflow projection retains nullable protection for earlier writers.",
	AboutOther: "The workflow projections retain nullable protection for earlier writers.",
}

var workflowStepPolicies = tableStage{
	Step: "workflow_step_policies", First: "20261229231701", Other: "20261229231700", Wait: "3s",
	About:      "The %s workflow projection follows the containing issue's protection.",
	AboutOther: "Workflow projection reads follow the containing issue's protection.",
}

const (
	workflowStepFunctions = "20261229231600_workflow_step_functions"
	workflowStepTriggers  = "20261229231601_workflow_step_triggers"
)

// RowSecurityWorkflowStepMigrations renders stored issue protection and request policies for historical workflow projections.
func RowSecurityWorkflowStepMigrations() ([]RowSecurityMigration, error) {
	up, down := map[string]string{}, map[string]string{}
	for _, name := range workflowStepTables {
		var adds, drops, readable []string
		for _, column := range rowSecurityStoredColumns(RowSecurityClasses, name) {
			quoted := pgx.Identifier{column.Name}.Sanitize()
			adds = append(adds, "add column "+quoted+" "+column.Type)
			drops = append(drops, "drop column "+quoted)
			readable = append(readable, quoted)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		up[name] = "alter table " + relation + " " + strings.Join(adds, ", ") + ";\n" +
			readerColumnGrantsSQL(fmt.Sprintf("    grant select (%s) on %s to dispatch_reader;\n", strings.Join(readable, ", "), relation))
		down[name] = "alter table " + relation + " " + strings.Join(drops, ", ") + ";\n"
	}
	migrations, err := RowSecurityClasses.reversedTableMigrations(workflowStepColumns, up, down)
	if err != nil {
		return nil, err
	}
	installed, _, err := installedObjects(migrationFiles, workflowStepFunctions)
	if err != nil {
		return nil, err
	}
	names, texts, err := registryObjects()
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, installed)
	migrations = append(migrations, stampMigrations(workflowStepFunctions, workflowStepTriggers,
		"set local lock_timeout = '500ms';\n", changed, restored)...)
	up, down = map[string]string{}, map[string]string{}
	for _, name := range append(slices.Clone(workflowStepTables), "workflow_step_fill") {
		rule, err := RowSecurityPredicate(RowSecurityClasses, name, "", requestRowViewer)
		if err != nil {
			return nil, err
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		up[name] = "alter table " + relation + " enable row level security;\n" +
			"create policy dispatch_row_security on " + relation + " to dispatch_app using (" + rule + ") with check (" + rule + ");\n" +
			"create policy dispatch_other_roles on " + relation + " using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));\n"
		down[name] = "drop policy dispatch_other_roles on " + relation + ";\n" +
			"drop policy dispatch_row_security on " + relation + ";\n" +
			"alter table " + relation + " disable row level security;\n"
	}
	policies, err := RowSecurityClasses.reversedTableMigrations(workflowStepPolicies, up, down)
	return append(migrations, policies...), err
}
