package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const repositoryViewerFunctions = "20261227134659_repository_viewer_functions"

// namedPullRequest finds the column by which a row names one pull request.
var namedPullRequest = regexp.MustCompile(`^p\.number = (t\.\w+) and `)

func numbersAt(list string, paths ...string) string {
	listed := make([]string, len(paths))
	for index, path := range paths {
		listed[index] = "jsonb_path_query_array(" + list + ", '" + path + "')"
	}
	return strings.Join(listed, " || ")
}

func queueBranchPullRequest(branch string) string {
	return "substring(" + branch + " from '^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-')"
}

func queueBranchNumbers(branch string) string {
	return "to_jsonb(array_remove(array[" + queueBranchPullRequest(branch) + "::numeric], null))"
}

func rowsOfRun(table string) string {
	return "public." + table + " run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)"
}

var (
	stagingPullRequests = numbersAt("t.members", "$[*].number", "$[*].lower")
	mergePullRequests   = numbersAt("t.layers", "$[*].number")

	// A run can name no pull request beside a batch that names some, so its own row, which then requires the source rule,
	// is no parent of the batch's row.
	runPullRequests = "coalesce((select jsonb_agg(run_row.pr_number) from " + rowsOfRun("delivery_runs") + " and run_row.pr_number is not null), '[]'::jsonb)"
	runCommit       = "coalesce((select max(run_row.head_sha) from " + rowsOfRun("delivery_runs") + "), (select max(run_row.head_sha) from " + rowsOfRun("ci_workflow_runs") + "))"

	causePullRequests = "to_jsonb(t.named) || " + runPullRequests + " || coalesce((select " + queueBranchNumbers("group_row.head_ref") +
		" from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)"
)

const runsOfPullRequest = "t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number))"

// headTargetOf is the pull requests that commit, SQL over row t, is or was a head of. when is a condition on t that has to
// hold too, or empty.
func headTargetOf(commit, when string) RowSecurityParent {
	edge := itemHeadsOf
	edge.On, edge.Value = strings.ReplaceAll(edge.On, "t.head_sha", commit), commit
	if when != "" {
		edge.On, edge.Value = when+" and "+edge.On, "(case when "+when+" then "+commit+" end)"
	}
	return edge
}

// runHeadTarget is the pull requests that the commit of the row's run is or was a head of.
func runHeadTarget() RowSecurityParent {
	const ofCommit = "run_row where run_row.head_sha = p.head_sha"
	edge := headTargetOf(runCommit, "")
	edge.Lookup = "t.run = any(array(select run_row.run_id from public.delivery_runs " + ofCommit +
		" union all select run_row.run_id from public.ci_workflow_runs " + ofCommit + "))"
	return edge
}

// listedTargetOf is the pull requests of the row's repository whose number is in numbers, SQL of a jsonb array over
// row t. lookup finds the rows that list pull request p. The numbers are one array, which the primary key of the items serves.
func listedTargetOf(numbers, lookup string) RowSecurityParent {
	edge := secondProjectOf(lateRowOf("pull_request_items", "p.repo = lower(t.repo) and p.number = any(array(select "+
		listedPullRequestNumber+" from jsonb_array_elements("+numbers+") listed(number)))"))
	edge.Lookup = lookup
	return edge
}

func arrayLists(numbers string) string { return "(" + numbers + ") @> jsonb_build_array(p.number)" }

func stagingOf(on string) RowSecurityParent {
	return secondProjectOf(lateRowOf("merge_bot_stagings", "p.repo = t.repo and "+on))
}

// ciRows are the relations whose rows GitHub sends for a commit, often before Dispatch knows whose commit it is.
var ciRows = []string{"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_workflow_jobs", "ci_workflow_runs"}

// runOfDefaultBranch is whether run, a row of ci_workflow_runs, is one of the default branch. A run is compared by the name
// of its branch alone, which a pull request from the same branch of a fork has too.
func runOfDefaultBranch(run string) string {
	return run + ".on_default_branch and not starts_with(" + run + ".event, 'pull_request')"
}

// ownRowOfDefaultBranch is whether row t of name belongs to the default branch, by what it stores beside its commit. A
// commit status names no run.
func ownRowOfDefaultBranch(name string) string {
	const stored = "exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(t.repo) and "
	switch name {
	case "ci_workflow_runs":
		// A stamp looks before its own row is stored.
		return "((" + runOfDefaultBranch("t") + ") is true)"
	case "ci_workflow_jobs":
		return stored + "run_row.run_id = t.run_id and " + runOfDefaultBranch("run_row") + ")"
	case "ci_check_runs", "ci_check_suites":
		return stored + "run_row.check_suite_id = t.check_suite_id and " + runOfDefaultBranch("run_row") + ")"
	case "delivery_runs":
		return "(" + namesDefaultBranch("t.head_branch") + " and not starts_with(coalesce(t.event, 'pull_request'), 'pull_request'))"
	case "branch_commits":
		// A stamp looks before its own row is stored.
		return "(t.on_default_branch or t.on_branch and " + namesDefaultBranch("t.branch") + ")"
	}
	return "false"
}

func namesDefaultBranch(branch string) string {
	return "exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.default_branch = " + branch + ")"
}

// joinsOfCommit gives a row of a run the pull requests that its commit joins as the head of none of them, by a merge group
// or a staging. The commit lands on the default branch as it is, and a run of that branch is no row of them.
func joinsOfCommit(name string) from {
	var joins from
	for _, join := range []struct{ table, on string }{
		{"merge_window_merge_groups", "p.repo = lower(t.repo) and p.head_sha = t.head_sha"},
		{"merge_bot_stagings", "p.sha = t.head_sha and lower(p.repo) = lower(t.repo)"},
	} {
		if own := ownRowOfDefaultBranch(name); own != "false" {
			join.on = "not " + own + " and " + join.on
		}
		joins = append(joins, secondProjectOf(lateRowOf(join.table, join.on)))
	}
	return joins
}

// onDefaultBranch is whether Dispatch knows that commit, SQL over row t, is on the default branch of the row's repository. A
// commit is also recorded on the branch that its pull request was merged into, and that can be any. merge_window_repositories
// holds no row of many a repository, so a record says itself where GitHub has named its branch as the default one.
func onDefaultBranch(commit string) string {
	return `(exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(t.repo) and run_row.head_sha = ` + commit + `
	and ` + runOfDefaultBranch("run_row") + `)
	or exists (select from public.branch_commits held where held.sha = ` + commit + ` and held.repo = lower(t.repo) and held.on_branch
	and (held.on_default_branch or ` + namesDefaultBranch("held.branch") + `))
	or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.base_sha = nullif(` + commit + `, '')))`
}

// groupInFront gives a merge group the pull requests of the group that it stands on, whose row holds those of every group
// before it. A group that has reached the default branch gives none, or each later one would take its pull requests too.
func groupInFront() RowSecurityParent {
	edge := secondProjectOf(lateRowOf("merge_window_merge_groups", "not "+onDefaultBranch("t.base_sha")+" and p.repo = t.repo and p.head_sha = t.base_sha"))
	edge.Awaited = "not " + onDefaultBranch("t.base_sha")
	return edge
}

// commitUnknown is whether neither the default branch nor one of joins says whose commit, SQL over row t of name, is. Its
// pull request can then be one that Dispatch has not stored, so the head that would name it is awaited.
func commitUnknown(name, commit string, joins from) string {
	named := []string{ownRowOfDefaultBranch(name), onDefaultBranch(commit)}
	for _, edge := range joins {
		named = append(named, "exists (select from public."+edge.Table+" p where "+edge.On+")")
	}
	return "not (" + strings.Join(named, " or ") + ")"
}

// awaitedHeadTargetOf is headTargetOf for a row that knows its pull requests by commit alone, or by joins.
func awaitedHeadTargetOf(name, commit string, joins ...RowSecurityParent) RowSecurityParent {
	edge := headTargetOf(commit, "")
	edge.Awaited = commitUnknown(name, commit, joins)
	return edge
}

// configureRepositoryRows gives each relation of a repository's rows the source rule, and the pull requests that its
// rows are about as targets.
func configureRepositoryRows(classes RowSecurityList) {
	for name, table := range classes {
		if table.Class == RowSecurityBeside {
			table.Activated = true
			classes[name] = table
			continue
		}
		if !slices.Contains(table.Parents, repositoryOf) && !slices.Contains(itemClaimTables, name) {
			continue
		}
		if !table.TargetOnly {
			table.Class, table.EachTarget, table.TargetOnly = RowSecurityLink, true, true
		}
		table.SourceRule, table.Activated = true, true
		table.Targets = slices.Clone(table.Targets)
		for index, edge := range table.Targets {
			table.Targets[index] = itemOf(edge)
		}
		classes[name] = table
	}
	for _, name := range append(slices.Clone(pullRequestClaimRoots), "pull_request_items") {
		table := classes[name]
		table.SourceRuleWhen, table.WordsUnreadWhen = "not (t.item_own_claimed and not t.item_words_unread)", "t.item_words_unread"
		classes[name] = table
	}
	inStaging := stagingOf("p.id = t.staging")
	// A read of the queue stores a group before the event that names its branch.
	groupHead := headTargetOf("t.head_sha", "")
	groupHead.Awaited = queueBranchPullRequest("t.head_ref") + " is null"
	runTargets := from{inStaging, listedTargetOf(runPullRequests, runsOfPullRequest), runHeadTarget()}
	groupOfCause, stagingOfCause := lateRowOf("merge_window_merge_groups", "p.repo = t.repo and p.head_sha = t.group_sha"), stagingOf("p.sha = t.group_sha")
	for name, targets := range map[string]from{
		"branch_commits":     {awaitedHeadTargetOf("branch_commits", "t.sha")},
		"ci_check_map_heads": {headTargetOf("t.commit_sha", "")},
		"ci_check_maps":      {headTargetOf("t.commit_sha", "")},
		"commit_holds":       {awaitedHeadTargetOf("commit_holds", "t.commit_sha"), awaitedHeadTargetOf("commit_holds", "t.merge_sha")},
		"commit_pull_reads":  {awaitedHeadTargetOf("commit_pull_reads", "t.sha")},
		"merge_bot_merges":   {inStaging, listedTargetOf(mergePullRequests, arrayLists(mergePullRequests))},
		"merge_bot_run_causes": {stagingOfCause,
			listedTargetOf(causePullRequests, "(t.named @> array[p.number] or "+runsOfPullRequest+" or t.group_sha = any(array(select group_row.head_sha"+
				" from public.merge_window_merge_groups group_row where "+queueBranchPullRequest("group_row.head_ref")+" = p.number::text)))"),
			awaitedHeadTargetOf("merge_bot_run_causes", "t.group_sha", groupOfCause, stagingOfCause), runHeadTarget()},
		"merge_bot_staging_cancels": runTargets,
		"merge_bot_staging_pushes":  runTargets,
		"merge_bot_stagings":        {listedTargetOf(stagingPullRequests, arrayLists(stagingPullRequests)), headTargetOf("t.sha", "")},
		"merge_window_merge_groups": {listedTargetOf(queueBranchNumbers("t.head_ref"), queueBranchPullRequest("t.head_ref")+" = p.number::text"), groupHead, groupInFront()},
	} {
		table := classes[name]
		table.giveTargets(name, targets)
		classes[name] = table
	}
	runHead := headTargetOf("t.head_sha", "t.pr_number is null")
	runHead.Awaited = "t.pr_number is null and " + commitUnknown("delivery_runs", "t.head_sha", joinsOfCommit("delivery_runs"))
	// A deploy of a run is known as its run is.
	runOfDeploy := classes["deploys"].Targets[0]
	runOfDeploy.On += " and p.words_unread is false"
	for name, more := range map[string]from{
		"delivery_runs":                  append(from{runHead}, joinsOfCommit("delivery_runs")...),
		"deploys":                        {awaitedHeadTargetOf("deploys", "t.commit_sha", runOfDeploy)},
		"merge_window_stack_lending":     {itemOf(pullRequestOf("lower_pr")), itemOf(pullRequestOf("lender_pr"))},
		"pull_request_attribution_moves": {itemOf(pullRequestOf("number"))},
	} {
		table := classes[name]
		table.Targets = slices.Concat(table.Targets, more)
		classes[name] = table
	}
	for _, name := range ciRows {
		table := classes[name]
		for index, edge := range table.Targets {
			if edge.Table == "pull_request_item_heads" {
				table.Targets[index].Awaited = commitUnknown(name, "t.head_sha", joinsOfCommit(name))
			}
		}
		table.Targets = append(table.Targets, joinsOfCommit(name)...)
		classes[name] = table
	}
	for name, table := range classes {
		var columns []string
		for _, edge := range table.Targets {
			if named := namedPullRequest.FindStringSubmatch(edge.On); named != nil && edge.Table == "pull_request_items" {
				columns = append(columns, named[1])
			}
		}
		if table.SourceRule && len(columns) != 0 {
			table.PullRequests = "jsonb_build_array(" + strings.Join(columns, ", ") + ")"
			classes[name] = table
		}
	}
	for name, numbers := range map[string]string{
		"delivery_changes":          "case when t.kind = 'pull_request' and t.ref ~ '^[0-9]{1,9}$' then jsonb_build_array(t.ref::integer) else '[]'::jsonb end",
		"merge_bot_merges":          mergePullRequests,
		"merge_bot_run_causes":      causePullRequests,
		"merge_bot_staging_cancels": runPullRequests,
		"merge_bot_staging_pushes":  runPullRequests,
		"merge_bot_stagings":        stagingPullRequests,
		"merge_bot_tree_checks":     numbersAt("coalesce(t.members, '[]'::jsonb)", "$[*].number") + " || to_jsonb(t.number)",
		"merge_window_merge_groups": queueBranchNumbers("t.head_ref"),
	} {
		table := classes[name]
		table.PullRequests = numbers
		classes[name] = table
	}
	for index, taken := range []struct {
		name string
		key  []string
	}{
		{"merge_window_merge_groups", []string{"received_at", "repo", "head_sha"}},
		{"merge_bot_stagings", []string{"repo", "id"}},
		{"ci_workflow_runs", []string{"run_id", "run_attempt"}},
		{"branch_commits", []string{"repo", "branch", "sha"}},
	} {
		table := classes[taken.name]
		table.KeyOrder, table.LockOrder = taken.key, 2510+10*index
		classes[taken.name] = table
	}
	groups := classes["merge_window_merge_groups"]
	groups.KeyOrderReason = "a group is stored after the one that it stands on, so a group in front is taken before those that take its keys"
	classes["merge_window_merge_groups"] = groups
	// The pull requests of these rows are read through a run or a group that can be stored after them, and that no edge names.
	// A merge group no longer takes those of the group in front once the commit of that one is known on the default branch. A
	// run of that branch passes nothing on, since its transaction already holds CI rows, which come after the groups. Nor does
	// a repository's tip: whoever stores one records its commit in branch_commits. A move of the tip would take the groups on
	// the new one before those on the old one, which a batch of CI rows takes first.
	const ofRun = "p.run = t.run_id and lower(p.repo) = lower(t.repo) and "
	for name, changes := range map[string]from{
		"ci_workflow_runs":          rowsOfNamedRun(ofRun + "t.head_sha <> ''"),
		"delivery_runs":             rowsOfNamedRun(ofRun + "coalesce(t.pr_number::text, t.head_sha) <> ''"),
		"branch_commits":            {rowOf("merge_window_merge_groups", "p.repo = t.repo and p.base_sha = t.sha and t.branch <> '' and t.on_branch")},
		"merge_window_merge_groups": {rowOf("merge_bot_run_causes", "p.repo = t.repo and p.group_sha = t.head_sha and t.head_ref <> ''")},
	} {
		table := classes[name]
		table.Changes = changes
		classes[name] = table
	}
}

func rowsOfNamedRun(on string) from {
	return from{rowOf("merge_bot_run_causes", on), rowOf("merge_bot_staging_cancels", on), rowOf("merge_bot_staging_pushes", on)}
}

func indexedLists(numbers string) string {
	return "using gin ((" + strings.ReplaceAll(numbers, "t.", "") + ") jsonb_path_ops)"
}

// repositoryRowIndexes let a changed pull request find its rows of the relations that grow with a repository's history.
var repositoryRowIndexes = []struct{ table, name, on string }{
	{"branch_commits", "branch_commits_sha", "(sha)"},
	{"commit_holds", "commit_holds_commit", "(commit_sha)"},
	{"commit_holds", "commit_holds_merge", "(merge_sha)"},
	{"delivery_runs", "delivery_runs_head", "(head_sha)"},
	{"delivery_runs", "delivery_runs_pull_request", "(pr_number)"},
	{"deploys", "deploys_commit", "(commit_sha)"},
	{"delivery_runs", "delivery_runs_run", "(run_id)"},
	{"merge_bot_merges", "merge_bot_merges_pull_requests", indexedLists(mergePullRequests)},
	{"merge_bot_run_causes", "merge_bot_run_causes_run", "(run)"},
	{"merge_bot_run_causes", "merge_bot_run_causes_group_sha", "(group_sha)"},
	{"merge_bot_run_causes", "merge_bot_run_causes_named", "using gin (named)"},
	{"merge_bot_staging_cancels", "merge_bot_staging_cancels_run", "(run)"},
	{"merge_bot_staging_pushes", "merge_bot_staging_pushes_run", "(run)"},
	{"merge_bot_stagings", "merge_bot_stagings_pull_requests", indexedLists(stagingPullRequests)},
	{"merge_bot_stagings", "merge_bot_stagings_sha", "(sha)"},
	{"merge_window_merge_groups", "merge_window_merge_groups_base", "(base_sha)"},
	{"merge_window_merge_groups", "merge_window_merge_groups_pull_request", "((" + strings.ReplaceAll(queueBranchPullRequest("t.head_ref"), "t.", "") + "))"},
}

// RowSecurityRepositoryRowMigrations renders the indexes and the policies of every relation of a repository's rows, and the
// two functions that those policies ask, in installation order. Each Down restores what its Up replaced.
func RowSecurityRepositoryRowMigrations() ([]RowSecurityMigration, error) {
	policies, opens := map[string]string{}, map[string]string{}
	for name, table := range repositoryRowRegistry {
		if table.Class != RowSecurityBeside && (!table.SourceRule || !table.sourceRuled()) {
			continue
		}
		var err error
		if policies[name], err = rowSecurityPolicySQL(repositoryRowRegistry, name); err != nil {
			return nil, err
		}
		if opens[name], err = closedPolicies(repositoryRowRegistry, name); err != nil {
			return nil, err
		}
	}
	migrations, err := repositoryRowRegistry.reversedTableMigrations(repositoryRowPolicies, policies, opens)
	if err != nil {
		return nil, err
	}
	migrations = slices.Concat(migrations, SmallTableIndexMigrations(), RepositoryLinkIndexMigrations(), []RowSecurityMigration{{
		Name: repositoryViewerFunctions,
		Up:   "-- Two owner-run functions answer which repositories the source rule closes to a viewer.\n" + viewerRepositoriesSQL(),
		Down: viewerRepositoriesDownSQL(),
	}})
	slices.SortFunc(migrations, func(a, b RowSecurityMigration) int { return strings.Compare(a.Name, b.Name) })
	return migrations, nil
}

var repositoryRowPolicies = tableStage{
	Step: "repository_row_policy", First: "20261227134701", Other: "20261227134750", Wait: "3s",
	About:      "A request reads a row of %s where it may read each pull request that the row is about, or where its repository is open to it.",
	AboutOther: "A request reads a row of these tables where it may read each pull request that the row is about, or where its repository is open to it.",
}

var repositoryColumns = tableStage{
	Step: "repository_columns", First: "20261225191804", Other: "20261225191803", Wait: "3s",
	About:      "A row of %s stores the projects of the pull requests that it is about, whether the source rule of its repository protects it, and whether some of those pull requests have words that are not read. The columns have no default: an earlier build writes without them.",
	AboutOther: "A row of these tables stores the projects of the pull requests that it is about, whether the source rule of its repository protects it, and whether some of those pull requests have words that are not read. The columns have no default: an earlier build writes without them.",
}

// RowSecurityRepositoryColumnMigrations adds to every relation of a repository's rows the keys that all later stages stamp.
// The item stage adds them to the tables that it creates.
func RowSecurityRepositoryColumnMigrations() ([]RowSecurityMigration, error) {
	columns := map[string]string{}
	for name, table := range repositoryRowRegistry {
		if !table.SourceRule || slices.Contains(itemClaimTables, name) {
			continue
		}
		var added, readable []string
		for _, column := range rowSecurityStoredColumns(repositoryRowRegistry, name) {
			quoted := pgx.Identifier{column.Name}.Sanitize()
			added = append(added, "add column "+quoted+" "+column.Type)
			readable = append(readable, quoted)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		columns[name] = fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(added, ", "))
		if table.sourceRuled() {
			columns[name] += readerColumnGrantsSQL(fmt.Sprintf("    grant select (%s) on %s to dispatch_reader;\n", strings.Join(readable, ", "), relation))
		}
	}
	return repositoryRowRegistry.tableMigrations(repositoryColumns, columns)
}
