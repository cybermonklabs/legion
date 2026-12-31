package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var taskWorkflowTables = []string{
	"project_repository_ids", "repository_default_branches", "workflow_launch_task_texts", "workflow_people_waits", "workflow_plan_cancellation_answers",
	"workflow_run_report_acceptances", "workflow_run_report_refusals", "workflow_task_attempt_inputs", "workflow_task_attempt_keys",
	"workflow_task_attempts", "workflow_task_carried_heads", "workflow_task_ci_failures", "workflow_task_defects", "workflow_task_failure_rounds",
	"workflow_task_import_continuations", "workflow_task_imports", "workflow_task_pull_requests", "workflow_task_readiness_repositories",
	"workflow_task_slots", "workflow_task_take_requests", "workflow_task_waits",
}

func taskWorkflowRegistry() RowSecurityList {
	classes := repositoryEventRegistry.withIssueListKeys()
	configureTaskWorkflow(classes)
	return classes
}

func configureTaskWorkflow(classes RowSecurityList) {
	for _, name := range taskWorkflowTables {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		table.ClosedLater = policyLater
		classes[name] = table
	}
	for _, name := range []string{"repository_default_branches", "workflow_task_readiness_repositories", "workflow_task_pull_requests", "workflow_task_carried_heads"} {
		table := classes[name]
		table.Parents = from{repositoryOf}
		table.EachTarget, table.Unkeyed, table.TargetOnly, table.SourceRule = true, true, true, true
		table.Surface = "relationships"
		switch name {
		case "workflow_task_pull_requests":
			table.Targets = from{itemOf(pullRequestOf("number")), rowOf("issues", "p.key = t.issue_key")}
			table.PullRequests = "jsonb_build_array(t.number)"
		case "workflow_task_carried_heads":
			table.Parents = from{rowOf("repo_projects", "p.repo = lower(t.repository)")}
			table.Repository = "t.repository"
			table.PullRequests = "jsonb_build_array(t.pull_request)"
			table.Targets = from{{Table: "pull_request_items", Second: true, Late: true,
				On:     "p.number = t.pull_request and p.repo = " + ItemRepositorySQL("t.repository"),
				Lookup: "lower(t.repository) = any(" + itemSpellings("p.repo") + ")"}, rowOf("issues", "p.key = t.issue_key")}
			table.KeyOrder = []string{"issue_key", "repository", "pull_request", "base_ref", "head_sha", "receipt_id", "base_sha"}
			table.OrdersRestamp = true
		}
		classes[name] = table
	}
}

func hasRepositoryParent(table RowSecurityTable) bool {
	return slices.Contains(table.Parents, rowOf("repo_projects", "p.repo = lower("+table.repository()+")"))
}

var taskWorkflowColumns = tableStage{
	Step: "task_workflow_columns", First: "20261231100001", Other: "20261231100000", Wait: "3s",
	About:      "A row of %s stores its parents' protection. Nullable columns let an earlier build write before the fill.",
	AboutOther: "These rows store their parents' protection. Nullable columns let an earlier build write before the fill.",
}

const (
	taskWorkflowFunctions = "20261231100100_task_workflow_functions"
	taskWorkflowTriggers  = "20261231100101_task_workflow_triggers"
)

var taskWorkflowIndexes = []struct{ version, table, name, columns string }{
	{"20261231100050", "workflow_task_pull_requests", "workflow_task_pull_requests_item", "((lower(repo)), number)"},
	{"20261231100051", "workflow_task_carried_heads", "workflow_task_carried_heads_item", "((lower(repository)), pull_request)"},
}

// RowSecurityTaskWorkflowMigrations renders the task workflow keys, lookup indexes, stamps and propagation, with their reverses.
func RowSecurityTaskWorkflowMigrations() ([]RowSecurityMigration, error) {
	classes := taskWorkflowRegistry()
	up, down := map[string]string{}, map[string]string{}
	for _, name := range taskWorkflowTables {
		if name == "project_repository_ids" {
			continue
		}
		var adds, drops, readable []string
		for _, column := range rowSecurityStoredColumns(classes, name) {
			quoted := pgx.Identifier{column.Name}.Sanitize()
			adds = append(adds, "add column "+quoted+" "+column.Type)
			drops = append(drops, "drop column "+quoted)
			readable = append(readable, quoted)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		up[name] = fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(adds, ", ")) +
			readerColumnGrantsSQL(fmt.Sprintf("    grant select (%s) on %s to dispatch_reader;\n", strings.Join(readable, ", "), relation))
		down[name] = fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(drops, ", "))
	}
	migrations, err := classes.reversedTableMigrations(taskWorkflowColumns, up, down)
	if err != nil {
		return nil, err
	}
	for _, index := range taskWorkflowIndexes {
		migrations = append(migrations, RowSecurityMigration{
			Name: index.version + "_" + index.name,
			Up:   "-- pgmigrate:non-transactional\n-- A changed pull request finds the task rows that name it.\ncreate index concurrently if not exists " + index.name + " on public." + index.table + " " + index.columns + ";\n",
			Down: "-- pgmigrate:non-transactional\ndrop index concurrently if exists public." + index.name + ";\n",
		})
	}
	installed, _, err := installedObjects(migrationFiles, taskWorkflowFunctions)
	if err != nil {
		return nil, err
	}
	names, texts, err := joinedObjects(classes)
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, installed)
	return append(migrations, stampMigrations(taskWorkflowFunctions, taskWorkflowTriggers,
		"-- Task workflow rows take their parents' protection, and parent changes pass it on.\nset local lock_timeout = '500ms';\n", changed, restored)...), nil
}
