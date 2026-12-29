package store

import "slices"

const runReadPolicy = "20261228025400_spec_check_run_reads_policy"

// repositoryEventRegistry is the registry that the stage of the copied events installs, before the stage of the issue
// lists and the workflow runs, 20261227153100, which has the stamps of the tables of issueListTables.
var repositoryEventRegistry RowSecurityList

var issueListTables = []string{"issues_never_appended", "workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"}

// issueCopies repeat the project of an issue beside what a list of issues reads. Their columns are older than every stage,
// and the last stage has their stamps.
var issueCopies = []string{"issue_folds", "issue_last_event"}

var serverWorkTables = []string{"ci_head_evidence", "ci_lane_covers", "ci_receipt_debts", "merge_window_base_force_pushes"}

var serverWorkPolicies = tableStage{
	Step: "server_work_policy", First: "20261227153710", Other: "20261227153701", Wait: "3s",
	About:      "The server reads and writes %s for its own work, as its owner. A request learns from it only what a function or a read under an owner rule answers for one file list.",
	AboutOther: "The server reads and writes these tables for its own work, as their owner. A request learns from them only what a function or a read under an owner rule answers for one head.",
}

var referenceQueueTables = []string{"refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_forms_owed", "refs_grammar_owed",
	"refs_one_source_owed", "refs_one_source_seed_owed", "refs_result_forms_owed", "refs_store_forms_owed"}

// referenceQueuePolicies comes after 20261228185400_queue_and_rank_trigger_owners: with the writer's rights, the triggers
// that fill these queues would end each save of a text once the queues are closed.
var referenceQueuePolicies = tableStage{
	Step: "reference_queue_policy", First: "20261229030100", Other: "20261229030000", Wait: "3s",
	About:      "%s names texts whose references a worker reads again. Triggers fill it and a save settles it as its owner, so no request needs a right on it.",
	AboutOther: "These queues name texts whose references a worker reads again. Triggers fill them and a save settles them as their owner, so no request needs a right on them.",
}

// runReadProjects are the projects that the refusal of a run names, where its repository is the default of several. The
// words of other refusals can quote what a run's author wrote, so only the whole start of this sentence counts.
const runReadProjects = `string_to_array(substring(t.reason from '^[^ ]+, the repository GitHub names run [0-9]+ by, is the default repository of the projects ([^:]+):'), ', ')`

// leaveToIssueListStage keeps the tables of the issue lists and the workflow runs out of the registries of the stages
// below theirs, where their columns do not exist yet, and issueCopies, whose stamps come later still.
func leaveToIssueListStage(classes RowSecurityList) {
	for _, name := range slices.Concat(issueListTables, issueCopies) {
		table := classes[name]
		table.Unkeyed, table.Activated = true, false
		classes[name] = table
	}
}

func configureMainTables(classes RowSecurityList) {
	reads := classes["spec_check_run_reads"]
	reads.NamedProjects = runReadProjects
	classes["spec_check_run_reads"] = reads
	for _, name := range slices.Concat(issueListTables, issueCopies, serverWorkTables, referenceQueueTables) {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
}

const runReadPolicyHeader = `-- The refusal of a run whose repository is the default of several projects names each of them. A request reads it where it
-- sees them all. The policy takes the names from the stored words, so it needs no fill and holds for what an earlier release
-- writes.
` + runReadLockTimeout

const runReadLockTimeout = "set local lock_timeout = '3s';\n"

// RowSecurityMainTableMigrations renders, above the stage of the issue lists, the policies of the records that the server
// keeps for its own work, of its queues and of the refusals of runs. Each Down restores what its Up replaced.
func RowSecurityMainTableMigrations() ([]RowSecurityMigration, error) {
	var migrations []RowSecurityMigration
	for _, closed := range []struct {
		stage  tableStage
		tables []string
	}{{serverWorkPolicies, serverWorkTables}, {referenceQueuePolicies, referenceQueueTables}} {
		up, down := map[string]string{}, map[string]string{}
		for _, name := range closed.tables {
			var err error
			if up[name], err = rowSecurityPolicySQL(RowSecurityClasses, name); err != nil {
				return nil, err
			}
			if down[name], err = closedPolicies(RowSecurityClasses, name); err != nil {
				return nil, err
			}
		}
		files, err := RowSecurityClasses.reversedTableMigrations(closed.stage, up, down)
		if err != nil {
			return nil, err
		}
		migrations = append(migrations, files...)
	}
	runReads := func(classes RowSecurityList) (string, error) {
		predicate, err := RowSecurityPredicate(classes, "spec_check_run_reads", "", requestRowViewer)
		return "alter policy " + RowSecurityPolicyName + " on public.spec_check_run_reads using (" + predicate + ") with check (" + predicate + ");\n", err
	}
	before, err := runReads(repositoryEventRegistry)
	if err != nil {
		return nil, err
	}
	after, err := runReads(RowSecurityClasses)
	if err != nil {
		return nil, err
	}
	return append(migrations, RowSecurityMigration{
		Name: runReadPolicy, Up: runReadPolicyHeader + after, Down: runReadLockTimeout + before,
	}), nil
}
