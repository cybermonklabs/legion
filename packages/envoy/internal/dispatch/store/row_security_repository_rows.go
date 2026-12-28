package store

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	repositoryRowFunctions = "20261227134659_repository_row_security_functions"
	repositoryRowSecurity  = "20261227134700_repository_row_security"
)

// joinedMigrationRegistry is the registry that the joined stage installs, before the rows of repositories take the
// source rule.
var joinedMigrationRegistry RowSecurityList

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
	return "substring(" + branch + " from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')"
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

// configureRepositoryRows gives each relation of a repository's rows the source rule, and the pull requests that its
// rows are about as targets.
func configureRepositoryRows(classes RowSecurityList) {
	for name, table := range classes {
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
	runTargets := from{inStaging, listedTargetOf(runPullRequests, runsOfPullRequest), runHeadTarget()}
	for name, targets := range map[string]from{
		"branch_commits":     {headTargetOf("t.sha", "")},
		"ci_check_map_heads": {headTargetOf("t.commit_sha", "")},
		"ci_check_maps":      {headTargetOf("t.commit_sha", "")},
		"commit_holds":       {headTargetOf("t.commit_sha", ""), headTargetOf("t.merge_sha", "")},
		"commit_pull_reads":  {headTargetOf("t.sha", "")},
		"deploys":            {headTargetOf("t.commit_sha", "")},
		"merge_bot_merges":   {inStaging, listedTargetOf(mergePullRequests, arrayLists(mergePullRequests))},
		"merge_bot_run_causes": {stagingOf("p.sha = t.group_sha"),
			listedTargetOf(causePullRequests, "(t.named @> array[p.number] or "+runsOfPullRequest+" or t.group_sha = any(array(select group_row.head_sha"+
				" from public.merge_window_merge_groups group_row where "+queueBranchPullRequest("group_row.head_ref")+" = p.number::text)))"),
			headTargetOf("t.group_sha", ""), runHeadTarget()},
		"merge_bot_staging_cancels": runTargets,
		"merge_bot_staging_pushes":  runTargets,
		"merge_bot_stagings":        {listedTargetOf(stagingPullRequests, arrayLists(stagingPullRequests)), headTargetOf("t.sha", "")},
		"merge_window_merge_groups": {listedTargetOf(queueBranchNumbers("t.head_ref"), queueBranchPullRequest("t.head_ref")+" = p.number::text"), headTargetOf("t.head_sha", "")},
	} {
		table := classes[name]
		table.Targets = targets
		classes[name] = table
	}
	for name, more := range map[string]from{
		"delivery_runs":                  {headTargetOf("t.head_sha", "t.pr_number is null")},
		"merge_window_stack_lending":     {itemOf(pullRequestOf("lower_pr")), itemOf(pullRequestOf("lender_pr"))},
		"pull_request_attribution_moves": {itemOf(pullRequestOf("number"))},
	} {
		table := classes[name]
		table.Targets = slices.Concat(table.Targets, more)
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
		{"ci_workflow_runs", []string{"run_id", "run_attempt"}},
		{"merge_window_merge_groups", []string{"repo", "head_sha"}},
		{"merge_bot_stagings", []string{"repo", "id"}},
	} {
		table := classes[taken.name]
		table.KeyOrder, table.LockOrder = taken.key, 2510+10*index
		classes[taken.name] = table
	}
	// The pull requests of these rows are read through a run or a group that can be stored after them, and that no edge names.
	const ofRun = "p.run = t.run_id and lower(p.repo) = lower(t.repo) and "
	for name, changes := range map[string]from{
		"ci_workflow_runs":          rowsOfNamedRun(ofRun + "t.head_sha <> ''"),
		"delivery_runs":             rowsOfNamedRun(ofRun + "coalesce(t.pr_number::text, t.head_sha) <> ''"),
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
	{"merge_window_merge_groups", "merge_window_merge_groups_pull_request", "((" + strings.ReplaceAll(queueBranchPullRequest("t.head_ref"), "t.", "") + "))"},
}

const repositoryRowColumnsHeader = `-- Each row about a GitHub repository stores the projects of the pull requests that it is about, whether the source rule
-- of its repository protects it, and whether some of those pull requests have own words that are not read.
-- The columns are nullable and have no default: an earlier build writes these tables without them.
set local lock_timeout = '500ms';
`

const repositoryRowSecurityHeader = `-- The stamps and the propagation keep the stored source rule of each row about a GitHub repository, and two owner-run
-- functions answer which repositories the rule closes to a viewer. The key fills whose progress ends in _source_rule give
-- the rows that are stored already their keys.
set local lock_timeout = '500ms';
`

const repositoryRowPoliciesHeader = `-- A request reads a row about a GitHub repository where it sees each project that the row's pull requests claim, and
-- where the source rule of the repository admits it. Every other role reads what it read before.
set local lock_timeout = '500ms';
`

// deliveryRunChangesSQL renders the change logs of delivery runs and their jobs, which leave out a write that changes
// protection alone. protection names further such columns.
func deliveryRunChangesSQL(protection ...string) string {
	var ignored strings.Builder
	for _, column := range protection {
		ignored.WriteString(", '" + column + "'")
	}
	return strings.ReplaceAll(deliveryRunChangesText, "<protection>", ignored.String())
}

const deliveryRunChangesText = `create or replace function public.delivery_runs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties'<protection>];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text, null, greatest(new.head_commit_at, new.started_at));
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('run', old.kind, old.repo, old.run_id::text, greatest(old.head_commit_at, old.started_at), null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text,
            greatest(old.head_commit_at, old.started_at), greatest(new.head_commit_at, new.started_at));
    end if;
    return null;
end $$;

create or replace function public.delivery_run_jobs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties'<protection>];
    r record;
    v_kind text;
    v_t timestamptz;
begin
    if tg_op = 'DELETE' then r := old; else r := new; end if;
    if tg_op = 'UPDATE' and (to_jsonb(old) - ignored) is not distinct from (to_jsonb(new) - ignored) then
        return null;
    end if;
    select kind, greatest(head_commit_at, started_at) into v_kind, v_t
    from delivery_runs where repo = r.repo and run_id = r.run_id;
    perform delivery_change_log('run_job', v_kind, r.repo, r.run_id::text, v_t, v_t);
    return null;
end $$;
`

// RowSecurityRepositoryRowMigrations renders the source rule of every relation of a repository's rows above the joined
// stage, in installation order. Each Down restores what its Up replaced.
func RowSecurityRepositoryRowMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityRepositoryRowMigrations(migrationFiles)
}

func rowSecurityRepositoryRowMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	installed, _, err := installedObjects(files, repositoryRowFunctions)
	if err != nil {
		return nil, err
	}
	names, texts, err := joinedObjects(repositoryRowRegistry)
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, installed)
	policies, opens := map[string]string{}, map[string]string{}
	for name, table := range repositoryRowRegistry {
		if !table.SourceRule || !table.sourceRuled() {
			continue
		}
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
	migrations = slices.Concat(migrations, SmallTableIndexMigrations(), RepositoryLinkIndexMigrations(),
		stampMigrations(repositoryRowFunctions, repositoryRowSecurity, repositoryRowSecurityHeader,
			viewerRepositoriesSQL()+deliveryRunChangesSQL("source_rule_required", "words_unread")+changed,
			restored+deliveryRunChangesSQL()+viewerRepositoriesDownSQL()))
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
