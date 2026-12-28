package store

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	mainTableColumns     = "20261227153000_issue_list_and_run_columns"
	mainTableMaintenance = "20261227153001_issue_list_maintenance"
	mainTableSecurity    = "20261227153100_issue_list_and_run_security"
	runReadPolicy        = "20261228025400_spec_check_run_reads_policy"
)

// repositoryEventRegistry is the registry that the stage of the copied events installs, before the tables of the issue
// lists, the workflow runs and the built-in search take their protection.
var repositoryEventRegistry RowSecurityList

// mainTablePolicies are the migrations of the policies, each with the tables that it locks. The writes of issues and
// events and the lists of issues hold the first three tables all the time, so no migration needs two of those free at once.
var mainTablePolicies = []struct {
	migration, header string
	tables            []string
}{
	{"20261227153101_issue_folds_policy", projectRowsPolicyHeader, []string{"issue_folds"}},
	{"20261227153102_issue_last_event_policy", projectRowsPolicyHeader, []string{"issue_last_event"}},
	{"20261227153103_issues_never_appended_policy", projectRowsPolicyHeader, []string{"issues_never_appended"}},
	{"20261227153104_workflow_run_policies", projectRowsPolicyHeader, []string{"workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"}},
	{"20261227153105_search_builtin_ranking_policy", serverRowsPolicyHeader, []string{"search_builtin_ranking"}},
	{"20261227153701_ci_and_window_server_policies", serverWorkPolicyHeader, []string{"ci_lane_covers", "ci_receipt_debts", "merge_window_base_force_pushes"}},
}

// issueListMaintenance are the trigger functions that keep the tables which the lists of issues read.
var issueListMaintenance = []string{
	"events_issue_last_event_delete", "events_issue_last_event_insert", "events_issue_last_event_truncate",
	"issue_folds_truncate", "issue_folds_write", "issues_never_appended_truncate", "issues_never_appended_write",
}

// runReadProjects are the projects that the refusal of a run names, where its repository is the default of several. The
// words of other refusals can quote what a run's author wrote, so only the whole start of this sentence counts.
const runReadProjects = `string_to_array(substring(t.reason from '^[^ ]+, the repository GitHub names run [0-9]+ by, is the default repository of the projects ([^:]+):'), ', ')`

func configureMainTables(classes RowSecurityList) {
	reads := classes["spec_check_run_reads"]
	reads.NamedProjects = runReadProjects
	classes["spec_check_run_reads"] = reads
	for _, stage := range mainTablePolicies {
		for _, name := range stage.tables {
			table := classes[name]
			table.Unkeyed, table.Activated = false, true
			classes[name] = table
		}
	}
}

const mainTableColumnsHeader = `-- The issues that never had an event and the three tables of the workflow runs store the project of their issue. The columns
-- are nullable and have no default: an earlier build writes these tables without them.
set local lock_timeout = '500ms';
`

const mainTableMaintenanceHeader = `-- These functions keep what the lists of issues read after every write of an issue and every event, and some of that is
-- hidden from the writer. Run as the writer, they would leave an issue below its newest event, and a policy would refuse a
-- write that the issue itself admits. Each keeps its other settings, and no row is read here.
`

const mainTableSecurityHeader = `-- The stamps give each row that is stored without its project the project of its issue. The key fills of the four tables give
-- the rows that are stored already theirs.
set local lock_timeout = '500ms';
`

const projectRowsPolicyHeader = `-- A request reads the rows of the projects that it sees. Every other role reads what it read before.
set local lock_timeout = '500ms';
`

const serverRowsPolicyHeader = `-- Only the start of a server reads or writes this record, as the owner of the tables, so no request reaches it.
set local lock_timeout = '500ms';
`

const serverWorkPolicyHeader = `-- The server reads and writes these tables for its own work, as their owner. A request learns from them only what a function
-- or a read under an owner rule answers for one head or one file list.
set local lock_timeout = '500ms';
`

const runReadPolicyHeader = `-- The refusal of a run whose repository is the default of several projects names each of them. A request reads it where it
-- sees them all. The policy takes the names from the stored words, so it needs no fill and holds for what an earlier release
-- writes.
` + runReadLockTimeout

const runReadLockTimeout = "set local lock_timeout = '3s';\n"

// RowSecurityMainTableMigrations renders, above the stage of the copied events and in installation order, the protection of
// the tables of the issue lists, the workflow runs and the built-in search. Each Down restores what its Up replaced.
func RowSecurityMainTableMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityMainTableMigrations(migrationFiles)
}

func rowSecurityMainTableMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	installed, _, err := installedObjects(files, mainTableColumns)
	if err != nil {
		return nil, err
	}
	names, texts, err := registryObjects()
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, installed)
	var columns, drops, grants strings.Builder
	var policies []RowSecurityMigration
	for _, stage := range mainTablePolicies {
		up, down := stage.header, "set local lock_timeout = '500ms';\n"
		for _, name := range stage.tables {
			relation := pgx.Identifier{"public", name}.Sanitize()
			locked := "lock table only " + relation + " in access exclusive mode nowait;\n"
			if repositoryEventRegistry[name].Unkeyed {
				var added, dropped, readable []string
				for _, column := range rowSecurityStoredColumns(RowSecurityClasses, name) {
					quoted := pgx.Identifier{column.Name}.Sanitize()
					added = append(added, "add column "+quoted+" "+column.Type)
					dropped = append(dropped, "drop column "+quoted)
					readable = append(readable, quoted)
				}
				fmt.Fprintf(&columns, "%salter table %s %s;\n", locked, relation, strings.Join(added, ", "))
				fmt.Fprintf(&drops, "%salter table %s %s;\n", locked, relation, strings.Join(dropped, ", "))
				fmt.Fprintf(&grants, "    grant select (%s) on %s to dispatch_reader;\n", strings.Join(readable, ", "), relation)
			}
			policy, err := rowSecurityPolicySQL(RowSecurityClasses, name)
			if err != nil {
				return nil, err
			}
			up += locked + policy
			down += locked + fmt.Sprintf("drop policy dispatch_other_roles on %s;\ndrop policy %s on %[1]s;\nalter table only %[1]s disable row level security;\n",
				relation, RowSecurityPolicyName)
			if RowSecurityClasses[name].Class == RowSecurityServer {
				down += "grant select, insert, update, delete on " + relation + " to " + RequestRole + ";\n"
			}
		}
		policies = append(policies, RowSecurityMigration{Name: stage.migration, Up: up, Down: down})
	}
	runReads := func(classes RowSecurityList) (string, error) {
		predicate, err := RowSecurityPredicate(classes, "spec_check_run_reads", "", requestRowViewer)
		return "lock table only public.spec_check_run_reads in access exclusive mode;\n" +
			"alter policy " + RowSecurityPolicyName + " on public.spec_check_run_reads using (" + predicate + ") with check (" + predicate + ");\n", err
	}
	before, err := runReads(repositoryEventRegistry)
	if err != nil {
		return nil, err
	}
	after, err := runReads(RowSecurityClasses)
	if err != nil {
		return nil, err
	}
	policies = append(policies, RowSecurityMigration{
		Name: runReadPolicy, Up: runReadPolicyHeader + after, Down: runReadLockTimeout + before,
	})
	var owned, returned strings.Builder
	for _, name := range issueListMaintenance {
		fmt.Fprintf(&owned, "alter function public.%s() security definer set search_path = pg_catalog, public, pg_temp;\nrevoke all on function public.%[1]s() from public;\n", name)
		fmt.Fprintf(&returned, "alter function public.%s() security invoker reset search_path;\ngrant execute on function public.%[1]s() to public;\n", name)
	}
	return slices.Concat([]RowSecurityMigration{{
		Name: mainTableColumns,
		Up:   mainTableColumnsHeader + columns.String() + readerColumnGrantsSQL(grants.String()),
		Down: "set local lock_timeout = '500ms';\n" + drops.String(),
	}, {
		Name: mainTableMaintenance,
		Up:   mainTableMaintenanceHeader + owned.String(),
		Down: returned.String(),
	}, {
		Name: mainTableSecurity,
		Up:   mainTableSecurityHeader + changed,
		Down: "set local lock_timeout = '500ms';\n" + restored,
	}}, policies), nil
}
