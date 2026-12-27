package store

import (
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	repositoryRowColumns  = "20261227134600_repository_row_columns"
	repositoryRowSecurity = "20261227134700_repository_row_security"
	repositoryRowPolicies = "20261227134701_repository_row_policies"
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
	groupPullRequests = numbersAt("t.members", "$[*].number", "$[*].lower") + " || " +
		numbersAt("t.left_out", "$[*].number", "$[*].behind") + " || " + numbersAt("t.verdicts", "$[*].number")
	stagingPullRequests   = numbersAt("t.members", "$[*].number", "$[*].lower")
	queueReadPullRequests = numbersAt("t.groups", "$[*].entries[*].number") + " || " + numbersAt("coalesce(t.entries, '[]'::jsonb)", "$[*].number")
	mergePullRequests     = numbersAt("t.layers", "$[*].number")

	// A run can name no pull request beside a batch that names some, so its own row, which then requires the source rule,
	// is no parent of the batch's row.
	runPullRequests = "coalesce((select jsonb_agg(run_row.pr_number) from " + rowsOfRun("delivery_runs") + " and run_row.pr_number is not null), '[]'::jsonb)"
	runCommit       = "coalesce((select max(run_row.head_sha) from " + rowsOfRun("delivery_runs") + "), (select max(run_row.head_sha) from " + rowsOfRun("ci_workflow_runs") + "))"

	causePullRequests = "to_jsonb(t.named) || " + runPullRequests + " || coalesce((select " + queueBranchNumbers("group_row.head_ref") +
		" from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)"
)

const (
	everyHeadOfPullRequest = "array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former" +
		" where lower(former.repo) = lower(p.repo) and former.number = p.number)"

	runsOfPullRequest = "t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number))"
)

func headsOf(edge RowSecurityParent) string {
	if edge.Table == "pull_request_heads" {
		return everyHeadOfPullRequest
	}
	return "array[p.head_sha]"
}

// headTargetsOf are the pull requests whose present, former or retained head is commit, SQL over row t. when is a
// condition on t that has to hold too, or empty.
func headTargetsOf(commit, when string) from {
	targets := pullRequestTargetsOf(headPullRequestsOf)
	for index := range targets {
		edge := &targets[index]
		edge.Lookup = commit + " = any(" + headsOf(*edge) + ")"
		edge.On = strings.ReplaceAll(edge.On, "t.head_sha", commit)
		if when != "" {
			edge.On = when + " and " + edge.On
		}
	}
	return targets
}

// runHeadTargets are the pull requests whose present, former or retained head is the commit of the row's run.
func runHeadTargets() from {
	targets := headTargetsOf(runCommit, "")
	for index := range targets {
		ofCommit := "run_row where run_row.head_sha = any(" + headsOf(targets[index]) + ")"
		targets[index].Lookup = "t.run = any(array(select run_row.run_id from public.delivery_runs " + ofCommit +
			" union all select run_row.run_id from public.ci_workflow_runs " + ofCommit + "))"
	}
	return targets
}

// listedTargetsOf are the pull requests of the row's repository whose number is in numbers, SQL of a jsonb array over
// row t. lookup finds the rows that list pull request p. The numbers are an array, as in headPullRequestsOf.
func listedTargetsOf(numbers, lookup string) from {
	targets := pullRequestTargetsOf(secondProjectOf(rowOf("pull_request_heads", "lower(p.repo) = lower(t.repo) and p.number = any(array(select "+
		listedPullRequestNumber+" from jsonb_array_elements("+numbers+") listed(number)))")))
	for index := range targets {
		targets[index].Lookup = lookup
	}
	return targets
}

func arrayLists(numbers string) string { return "(" + numbers + ") @> jsonb_build_array(p.number)" }

func stagingOf(on string) RowSecurityParent {
	return secondProjectOf(rowOf("merge_bot_stagings", "p.repo = t.repo and "+on))
}

// configureRepositoryRows gives each relation of a repository's rows the source rule, and the pull requests that its
// rows are about as targets.
func configureRepositoryRows(classes RowSecurityList) {
	for name, table := range classes {
		if !slices.Contains(table.Parents, repositoryOf) && name != "pull_request_items" && name != "pull_request_item_heads" {
			continue
		}
		if !table.TargetOnly {
			table.Class, table.EachTarget, table.TargetOnly = RowSecurityLink, true, true
		}
		table.SourceRule, table.Activated = true, true
		for index, edge := range table.Targets {
			if edge.On == headPullRequestsOf.On || edge.On == readThroughHeadsOf.On {
				table.Targets[index].Lookup = "t.head_sha = any(" + everyHeadOfPullRequest + ")"
			}
		}
		classes[name] = table
	}
	for _, name := range append(slices.Clone(pullRequestClaimRoots), "pull_request_items") {
		table := classes[name]
		table.SourceRuleWhen, table.WordsUnreadWhen = "not (t.item_own_claimed and not t.item_words_unread)", "t.item_words_unread"
		classes[name] = table
	}
	inStaging := stagingOf("p.id = t.staging")
	runTargets := append(listedTargetsOf(runPullRequests, runsOfPullRequest), runHeadTargets()...)
	for name, targets := range map[string]from{
		"branch_commits":        headTargetsOf("t.sha", ""),
		"ci_check_map_heads":    headTargetsOf("t.commit_sha", ""),
		"ci_check_maps":         headTargetsOf("t.commit_sha", ""),
		"commit_holds":          slices.Concat(headTargetsOf("t.commit_sha", ""), headTargetsOf("t.merge_sha", "")),
		"commit_pull_reads":     headTargetsOf("t.sha", ""),
		"deploys":               headTargetsOf("t.commit_sha", ""),
		"merge_bot_groups":      listedTargetsOf(groupPullRequests, arrayLists(groupPullRequests)),
		"merge_bot_merges":      append(from{inStaging}, listedTargetsOf(mergePullRequests, arrayLists(mergePullRequests))...),
		"merge_bot_queue_reads": listedTargetsOf(queueReadPullRequests, arrayLists(queueReadPullRequests)),
		"merge_bot_run_causes": slices.Concat(from{stagingOf("p.sha = t.group_sha")},
			listedTargetsOf(causePullRequests, "(t.named @> array[p.number] or "+runsOfPullRequest+" or t.group_sha = any(array(select group_row.head_sha"+
				" from public.merge_window_merge_groups group_row where "+queueBranchPullRequest("group_row.head_ref")+" = p.number::text)))"),
			headTargetsOf("t.group_sha", ""), runHeadTargets()),
		"merge_bot_staging_cancels": append(from{inStaging}, runTargets...),
		"merge_bot_staging_pushes":  append(from{inStaging}, runTargets...),
		"merge_bot_stagings": slices.Concat(from{secondProjectOf(rowOf("merge_bot_groups", "p.repo = t.repo and p.id = t.group_id"))},
			listedTargetsOf(stagingPullRequests, arrayLists(stagingPullRequests)), headTargetsOf("t.sha", "")),
		"merge_window_merge_groups": append(listedTargetsOf(queueBranchNumbers("t.head_ref"), queueBranchPullRequest("t.head_ref")+" = p.number::text"),
			headTargetsOf("t.head_sha", "")...),
	} {
		table := classes[name]
		table.Targets = targets
		classes[name] = table
	}
	for name, more := range map[string]from{
		"delivery_runs":                  headTargetsOf("t.head_sha", "t.pr_number is null"),
		"merge_window_stack_lending":     slices.Concat(pullRequestTargetsOf(pullRequestOf("lower_pr")), pullRequestTargetsOf(pullRequestOf("lender_pr"))),
		"pull_request_attribution_moves": pullRequestTargetsOf(pullRequestOf("number")),
	} {
		table := classes[name]
		table.Targets = slices.Concat(table.Targets, more)
		classes[name] = table
	}
	for name, table := range classes {
		var columns []string
		for _, edge := range table.Targets {
			if named := namedPullRequest.FindStringSubmatch(edge.On); named != nil && edge.Table == "pull_request_heads" {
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
		"merge_bot_groups":          groupPullRequests,
		"merge_bot_merges":          mergePullRequests,
		"merge_bot_queue_reads":     queueReadPullRequests,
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
		{"merge_bot_groups", []string{"repo", "id"}},
		{"merge_bot_stagings", []string{"repo", "id"}},
	} {
		table := classes[taken.name]
		table.KeyOrder, table.LockOrder = taken.key, 2510+10*index
		classes[taken.name] = table
	}
	// A row can be stored before the group, the staging or the run that it names.
	const (
		ofRun     = "p.run = t.run_id and lower(p.repo) = lower(t.repo) and "
		ofStaging = "p.repo = t.repo and p.staging = t.id"
	)
	for name, changes := range map[string]from{
		"ci_workflow_runs": rowsOfNamedRun(ofRun + "t.head_sha <> ''"),
		"delivery_runs":    rowsOfNamedRun(ofRun + "coalesce(t.pr_number::text, t.head_sha) <> ''"),
		"merge_bot_groups": {rowOf("merge_bot_stagings", "p.repo = t.repo and p.group_id = t.id")},
		"merge_bot_stagings": {
			rowOf("merge_bot_merges", ofStaging), rowOf("merge_bot_run_causes", "p.repo = t.repo and p.group_sha = t.sha"),
			rowOf("merge_bot_staging_cancels", ofStaging), rowOf("merge_bot_staging_pushes", ofStaging),
		},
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
var repositoryRowIndexes = []struct{ migration, table, name, on string }{
	{"20261227134601", "branch_commits", "branch_commits_sha", "(sha)"},
	{"20261227134602", "commit_holds", "commit_holds_commit", "(commit_sha)"},
	{"20261227134603", "commit_holds", "commit_holds_merge", "(merge_sha)"},
	{"20261227134604", "delivery_runs", "delivery_runs_head", "(head_sha)"},
	{"20261227134605", "delivery_runs", "delivery_runs_pull_request", "(pr_number)"},
	{"20261227134606", "deploys", "deploys_commit", "(commit_sha)"},
	{"20261227134607", "merge_bot_groups", "merge_bot_groups_pull_requests", indexedLists(groupPullRequests)},
	{"20261227134608", "merge_bot_merges", "merge_bot_merges_pull_requests", indexedLists(mergePullRequests)},
	{"20261227134609", "merge_bot_queue_reads", "merge_bot_queue_reads_pull_requests", indexedLists(queueReadPullRequests)},
	{"20261227134610", "merge_bot_run_causes", "merge_bot_run_causes_run", "(run)"},
	{"20261227134611", "merge_bot_run_causes", "merge_bot_run_causes_group_sha", "(group_sha)"},
	{"20261227134612", "merge_bot_run_causes", "merge_bot_run_causes_named", "using gin (named)"},
	{"20261227134613", "merge_bot_staging_cancels", "merge_bot_staging_cancels_run", "(run)"},
	{"20261227134614", "merge_bot_staging_pushes", "merge_bot_staging_pushes_run", "(run)"},
	{"20261227134615", "merge_bot_stagings", "merge_bot_stagings_group", "(group_id)"},
	{"20261227134616", "merge_bot_stagings", "merge_bot_stagings_pull_requests", indexedLists(stagingPullRequests)},
	{"20261227134617", "merge_bot_stagings", "merge_bot_stagings_sha", "(sha)"},
	{"20261227134618", "merge_window_merge_groups", "merge_window_merge_groups_pull_request", "((" + strings.ReplaceAll(queueBranchPullRequest("t.head_ref"), "t.", "") + "))"},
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
        'project_key', 'owner', 'parties', 'target_project_key', 'target_project_keys', 'target_owner_required', 'target_parties',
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
    ignored constant text[] := array['project_key', 'owner', 'parties', 'target_project_key', 'target_project_keys', 'target_owner_required', 'target_parties',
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
	installed, _, err := installedObjects(files, repositoryRowColumns)
	if err != nil {
		return nil, err
	}
	names, texts, err := joinedObjects(repositoryRowRegistry)
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, installed)
	var columns, drops, grants, policies, opens strings.Builder
	for _, name := range slices.Sorted(maps.Keys(repositoryRowRegistry)) {
		table := repositoryRowRegistry[name]
		if !table.SourceRule {
			continue
		}
		var held []RowSecurityColumn
		if joinedMigrationRegistry[name].installed() {
			held = rowSecurityStoredColumns(joinedMigrationRegistry, name)
		}
		var added, dropped, readable []string
		for _, column := range rowSecurityStoredColumns(repositoryRowRegistry, name) {
			if slices.Contains(held, column) {
				continue
			}
			quoted := pgx.Identifier{column.Name}.Sanitize()
			added = append(added, "add column "+quoted+" "+column.Type)
			dropped = append(dropped, "drop column "+quoted)
			readable = append(readable, quoted)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		fmt.Fprintf(&columns, "alter table %s %s;\n", relation, strings.Join(added, ", "))
		fmt.Fprintf(&drops, "alter table %s %s;\n", relation, strings.Join(dropped, ", "))
		if !table.sourceRuled() {
			continue
		}
		fmt.Fprintf(&grants, "    grant select (%s) on %s to dispatch_reader;\n", strings.Join(readable, ", "), relation)
		policy, err := rowSecurityPolicySQL(repositoryRowRegistry, name)
		if err != nil {
			return nil, err
		}
		policies.WriteString(policy)
		fmt.Fprintf(&opens, "drop policy dispatch_other_roles on %s;\ndrop policy %s on %[1]s;\nalter table only %[1]s disable row level security;\n",
			relation, RowSecurityPolicyName)
	}
	migrations := []RowSecurityMigration{{
		Name: repositoryRowColumns,
		Up:   repositoryRowColumnsHeader + columns.String() + readerColumnGrantsSQL(grants.String()),
		Down: "set local lock_timeout = '500ms';\n" + drops.String(),
	}}
	for _, index := range repositoryRowIndexes {
		migrations = append(migrations, RowSecurityMigration{
			Name: index.migration + "_" + index.name,
			Up: "-- pgmigrate:non-transactional\n-- A changed pull request must find its rows of " + index.table + " without reading the rest.\n" +
				"create index concurrently if not exists " + index.name + "\n    on public." + index.table + " " + index.on + ";\n",
			Down: "drop index concurrently if exists public." + index.name + ";\n",
		})
	}
	return append(migrations, RowSecurityMigration{
		Name: repositoryRowSecurity,
		Up:   repositoryRowSecurityHeader + viewerRepositoriesSQL() + deliveryRunChangesSQL("source_rule_required", "words_unread") + changed,
		Down: "set local lock_timeout = '500ms';\n" + restored + deliveryRunChangesSQL() + viewerRepositoriesDownSQL(),
	}, RowSecurityMigration{
		Name: repositoryRowPolicies,
		Up:   repositoryRowPoliciesHeader + policies.String(),
		Down: "set local lock_timeout = '500ms';\n" + opens.String(),
	}), nil
}
