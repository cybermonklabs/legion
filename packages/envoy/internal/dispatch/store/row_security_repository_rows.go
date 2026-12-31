package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const repositoryViewerFunctions = "20261227134659_repository_viewer_functions"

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

	runPullRequests = "coalesce((select jsonb_agg(run_row.pr_number) from " + rowsOfRun("delivery_runs") + " and run_row.pr_number is not null), '[]'::jsonb)"
	runCommit       = "coalesce((select max(run_row.head_sha) from " + rowsOfRun("delivery_runs") + "), (select max(run_row.head_sha) from " + rowsOfRun("ci_workflow_runs") + "))"

	causePullRequests = "to_jsonb(t.named) || " + runPullRequests
)

const runsOfPullRequest = "t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number))"

func headTargetOf(commit, when string) RowSecurityParent {
	edge := itemHeadsOf
	edge.On, edge.Value = strings.ReplaceAll(edge.On, "t.head_sha", commit), commit
	if when != "" {
		edge.On, edge.Value = when+" and "+edge.On, "(case when "+when+" then "+commit+" end)"
	}
	return edge
}

func runHeadTarget() RowSecurityParent {
	const ofCommit = "run_row where run_row.head_sha = p.head_sha"
	edge := headTargetOf(runCommit, "")
	edge.Lookup = "t.run = any(array(select run_row.run_id from public.delivery_runs " + ofCommit +
		" union all select run_row.run_id from public.ci_workflow_runs " + ofCommit + "))"
	return edge
}

func listedTargetOf(numbers, lookup string) RowSecurityParent {
	edge := secondProjectOf(lateRowOf("pull_request_items", "p.repo = "+ItemRepositorySQL("t.repo")+" and p.number = any(array(select "+
		listedPullRequestNumber+" from jsonb_array_elements("+numbers+") listed(number)))"))
	edge.Lookup = lookup
	return edge
}

func arrayLists(numbers string) string { return "(" + numbers + ") @> jsonb_build_array(p.number)" }

func stagingOf(on string) RowSecurityParent {
	return secondProjectOf(lateRowOf("merge_bot_stagings", "p.repo = t.repo and "+on))
}

var ciRows = []string{"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_workflow_jobs", "ci_workflow_runs"}

func runOfDefaultBranch(run string) string {
	return run + ".on_default_branch and not starts_with(" + run + ".event, 'pull_request')"
}

func ownRowOfDefaultBranch(name string) string {
	const stored = "exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(t.repo) and "
	switch name {
	case "ci_workflow_runs":
		return "((" + runOfDefaultBranch("t") + ") is true)"
	case "ci_workflow_jobs":
		return stored + "run_row.run_id = t.run_id and " + runOfDefaultBranch("run_row") + ")"
	case "ci_check_runs", "ci_check_suites":
		return stored + "run_row.check_suite_id = t.check_suite_id and " + runOfDefaultBranch("run_row") + ")"
	case "delivery_runs":
		return "(" + namesDefaultBranch("t.repo", "t.head_branch") + " and " + isRunOfPush("t") + ")"
	case "branch_commits":
		return "t.on_default_branch"
	}
	return "false"
}

func isRunOfPush(run string) string {
	return "not starts_with(coalesce(" + run + ".event, 'pull_request'), 'pull_request')"
}

const defaultBranchProof = "interval '1 hour'"

func defaultBranchOf(repo string) string {
	return "(select " + RepositoryDefaultBranch + " from (values (" + repo + ")) h(repo) " +
		strings.ReplaceAll(PullRequestDefaultBranchJoins, "left join ", "left join public.") +
		" where greatest(r.read_at, b.read_at) > statement_timestamp() - " + defaultBranchProof + ")"
}

func namesDefaultBranch(repo, branch string) string {
	return "coalesce(" + defaultBranchOf(repo) + " = " + branch + ", false)"
}

func joinsOfCommit(name, commit string) from {
	group := lateRowOf("merge_window_merge_groups", "p.repo = lower(t.repo) and p.head_sha = "+commit)
	staging := lateRowOf("merge_bot_stagings", "lower(p.repo) = lower(t.repo) and (p.sha = "+commit+" or p.commits @> jsonb_build_array("+commit+"))")
	staging.Lookup = commit + " = any(array(" + commitsOfStaging("p") + "))"
	joins := from{secondProjectOf(group), secondProjectOf(staging)}
	if own := ownRowOfDefaultBranch(name); own != "false" {
		for index := range joins {
			joins[index].On = "not " + own + " and " + joins[index].On
		}
	}
	return joins
}

func commitsOfStaging(staging string) string {
	return "select " + staging + ".sha union all select listed.sha #>> '{}' from jsonb_path_query(" + staging + ".commits, '$[*]') listed(sha)"
}

func onDefaultBranch(commit string) string {
	return `(exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(t.repo) and run_row.head_sha = ` + commit + `
	and ` + runOfDefaultBranch("run_row") + ` offset 0)
	or exists (select from public.branch_commits held where held.sha = ` + commit + ` and held.repo = lower(t.repo) and held.on_default_branch offset 0)
	or exists (select from public.merge_window_repositories known where known.repo = lower(t.repo) and known.base_sha = nullif(` + commit + `, '')))`
}

func groupInFront() RowSecurityParent {
	edge := secondProjectOf(lateRowOf("merge_window_merge_groups", "not "+onDefaultBranch("t.base_sha")+" and p.repo = t.repo and p.head_sha = t.base_sha"))
	edge.Awaited, edge.Value = "not "+onDefaultBranch("t.base_sha"), "t.base_sha"
	return edge
}

func commitUnknown(name, commit string, joins from) string {
	named := []string{ownRowOfDefaultBranch(name), onDefaultBranch(commit)}
	for _, edge := range joins {
		named = append(named, "exists (select from public."+edge.Table+" p where "+edge.On+")")
	}
	return "not (" + strings.Join(named, " or ") + ")"
}

func awaitedHeadTargetOf(name, commit string, joins ...RowSecurityParent) RowSecurityParent {
	edge := headTargetOf(commit, "")
	edge.Awaited = commitUnknown(name, commit, joins)
	return edge
}

func awaitedCommitTargetsOf(name string, commits ...string) from {
	var targets from
	for _, commit := range commits {
		joins := joinsOfCommit(name, commit)
		targets = append(append(targets, awaitedHeadTargetOf(name, commit, joins...)), joins...)
	}
	return targets
}

func configureRepositoryRows(classes RowSecurityList) {
	for name, table := range classes {
		if table.Class == RowSecurityBeside {
			table.Beside, table.Activated = itemOf(table.Beside), true
			classes[name] = table
			continue
		}
		if !slices.Contains(table.Parents, repositoryOf) && !slices.Contains(itemClaimTables, name) {
			continue
		}
		if !table.TargetOnly {
			table.Class, table.EachTarget, table.TargetOnly = RowSecurityLink, true, true
		}
		table.SourceRule, table.EveryProjectReader, table.Activated = true, true, true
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
	groupHead := headTargetOf("t.head_sha", "")
	groupHead.Awaited = queueBranchPullRequest("t.head_ref") + " is null"
	runTargets := from{inStaging, listedTargetOf(runPullRequests, runsOfPullRequest), runHeadTarget()}
	for name, targets := range map[string]from{
		"branch_commits":     awaitedCommitTargetsOf("branch_commits", "t.sha"),
		"ci_check_map_heads": {headTargetOf("t.commit_sha", "")},
		"ci_check_maps":      {headTargetOf("t.commit_sha", "")},
		"commit_holds":       awaitedCommitTargetsOf("commit_holds", "t.commit_sha", "t.merge_sha"),
		"commit_pull_reads":  awaitedCommitTargetsOf("commit_pull_reads", "t.sha"),
		"merge_bot_merges":   {inStaging, listedTargetOf(mergePullRequests, arrayLists(mergePullRequests))},
		"merge_bot_run_causes": append(awaitedCommitTargetsOf("merge_bot_run_causes", "t.group_sha"),
			listedTargetOf(causePullRequests, "(t.named @> array[p.number] or "+runsOfPullRequest+")"), runHeadTarget()),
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
	runHead.Awaited = "t.pr_number is null and " + commitUnknown("delivery_runs", "t.head_sha", joinsOfCommit("delivery_runs", "t.head_sha"))
	runOfDeploy := classes["deploys"].Targets[0]
	runOfDeploy.On += " and p.head_sha = t.commit_sha and p.words_unread is false"
	for name, more := range map[string]from{
		"delivery_runs":                  append(from{runHead}, joinsOfCommit("delivery_runs", "t.head_sha")...),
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
				table.Targets[index].Awaited = commitUnknown(name, "t.head_sha", joinsOfCommit(name, "t.head_sha"))
			}
		}
		table.Targets = append(table.Targets, joinsOfCommit(name, "t.head_sha")...)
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
		"delivery_changes":          "case when t.ref ~ '^[1-9][0-9]{0,9}$' then case when t.ref::bigint <= 2147483647 then case when t.kind = 'pull_request' then jsonb_build_array(t.ref::integer) else '[]'::jsonb end else '[]'::jsonb end else '[]'::jsonb end",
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
	for index, taken := range []struct {
		name string
		key  []string
	}{
		{"ci_workflow_runs", []string{"run_id", "run_attempt"}},
		{"ci_check_runs", []string{"check_run_id"}},
		{"ci_check_suites", []string{"check_suite_id"}},
		{"ci_commit_statuses", []string{"repo", "head_sha", "context"}},
		{"ci_workflow_jobs", []string{"job_id"}},
	} {
		table := classes[taken.name]
		table.KeyOrder, table.LockOrder, table.OrdersRestamp = taken.key, 2530+index, true
		classes[taken.name] = table
	}
	groups := classes["merge_window_merge_groups"]
	groups.Commits = "select t.head_sha"
	groups.KeyOrderReason = "a group is stored after the one that it stands on, so a group in front is taken before those that take its keys"
	classes["merge_window_merge_groups"] = groups
	stagings := classes["merge_bot_stagings"]
	stagings.Commits = commitsOfStaging("t")
	classes["merge_bot_stagings"] = stagings
	const ofRun = "p.run = t.run_id and lower(p.repo) = lower(t.repo) and "
	for name, changes := range map[string]from{
		"ci_workflow_runs": rowsOfNamedRun(ofRun + "t.head_sha <> ''"),
		"delivery_runs":    rowsOfNamedRun(ofRun + "coalesce(t.pr_number::text, t.head_sha) <> ''"),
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

var repositoryRowIndexes = []struct{ table, name, on string }{
	{"branch_commits", "branch_commits_sha", "(sha)"},
	{"commit_holds", "commit_holds_commit", "(commit_sha)"},
	{"commit_holds", "commit_holds_merge", "(merge_sha)"},
	{"delivery_runs", "delivery_runs_head", "(head_sha)"},
	{"delivery_runs", "delivery_runs_pull_request", "(pr_number)"},
	{"deploys", "deploys_commit", "(commit_sha)"},
	{"delivery_runs", "delivery_runs_run", "(run_id)"},
	{"delivery_runs", "delivery_runs_waiting", "(lower(repo), head_branch)\n    where words_unread"},
	{"merge_bot_merges", "merge_bot_merges_pull_requests", indexedLists(mergePullRequests)},
	{"merge_bot_run_causes", "merge_bot_run_causes_run", "(run)"},
	{"merge_bot_run_causes", "merge_bot_run_causes_group_sha", "(group_sha)"},
	{"merge_bot_run_causes", "merge_bot_run_causes_named", "using gin (named)"},
	{"merge_bot_staging_cancels", "merge_bot_staging_cancels_run", "(run)"},
	{"merge_bot_staging_pushes", "merge_bot_staging_pushes_run", "(run)"},
	{"merge_bot_stagings", "merge_bot_stagings_pull_requests", indexedLists(stagingPullRequests)},
	{"merge_bot_stagings", "merge_bot_stagings_commits", "using gin (commits jsonb_path_ops)"},
	{"merge_bot_stagings", "merge_bot_stagings_sha", "(sha)"},
	{"merge_window_merge_groups", "merge_window_merge_groups_base", "(base_sha)"},
	{"merge_window_merge_groups", "merge_window_merge_groups_pull_request", "((" + strings.ReplaceAll(queueBranchPullRequest("t.head_ref"), "t.", "") + "))"},
}

// RowSecurityRepositoryRowMigrations renders the indexes of every relation of a repository's rows, and the two functions that
// say which repositories the source rule closes, in installation order. Each Down restores what its Up replaced.
func RowSecurityRepositoryRowMigrations() []RowSecurityMigration {
	migrations := slices.Concat(SmallTableIndexMigrations(), RepositoryLinkIndexMigrations(), []RowSecurityMigration{{
		Name: repositoryViewerFunctions,
		Up:   "-- Two owner-run functions answer which repositories the source rule closes to a viewer.\n" + viewerRepositoriesSQL(),
		Down: viewerRepositoriesDownSQL(),
	}})
	slices.SortFunc(migrations, func(a, b RowSecurityMigration) int { return strings.Compare(a.Name, b.Name) })
	return migrations
}

var repositoryColumns = tableStage{
	Step: "repository_columns", First: "20261229080005", Other: "20261229080004", Wait: "3s",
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
