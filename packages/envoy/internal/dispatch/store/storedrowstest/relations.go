package storedrowstest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Place is a relation, or the events of one type on one owner, that holds a row of each subject of some kinds.
type Place struct {
	kinds []Kind
	// only leaves out the subjects of those kinds that the place cannot hold.
	only func(*Subject) bool
	// number is SQL of the number of the subject that a row is about.
	number string
	// from is the relation, with the condition that finds the rows.
	from string
	// project is the one that an event stands on.
	project string
	// everyProject says that a row is for a reader of every project alone.
	everyProject bool
	// listedAlone says that a row takes its readers from the pull requests that it lists, and from none that its batch left
	// out.
	listedAlone bool
}

type relation struct {
	Place
	// insert reads the subjects as s.
	insert string
}

const subjectsSQL = `
	with given as (
		select * from jsonb_to_recordset($1::jsonb) as given(n integer, repo text, kind text, pull boolean, commit text, batch uuid, title text, branch text,
			url text, at timestamptz, title_keys text[], body_keys text[], branch_keys text[], cites text[], unread boolean, merged boolean, program text, headless boolean,
			read_through text, attributed text, issue text, former_head_of integer[], listed integer[], left_out integer[],
			lender integer, lower_issue text, lender_issue text, departure_owed text, staging_owed text)
	), s as materialized (
		select given.*, members.list as members, 'a' || right(given.commit, 39) as built, coalesce(leaving.list, '[]') as leaves
		from given cross join lateral (
			select coalesce(jsonb_agg(jsonb_build_object('number', member, 'head', lpad(member::text, 40, '0'), 'position', place,
				'rank', jsonb_strip_nulls(jsonb_build_object('known', true, 'has_issue', coalesce(nullif(given.staging_owed, ''), merged.issue_key) is not null,
					'issue_key', coalesce(nullif(given.staging_owed, ''), merged.issue_key)))) order by place), '[]') as list
			from unnest(given.listed) with ordinality held(member, place)
				left join public.delivery_pull_requests merged on merged.repo = given.repo and merged.number = member
		) members left join lateral (
			select jsonb_agg(jsonb_build_object('number', member, 'head', lpad(member::text, 40, '0'), 'reason', 'held', 'rank', '{"known":true}'::jsonb)) as list
			from unnest(given.left_out) member
		) leaving on true
	)
`

const (
	numberOfCommit = "ltrim(%s, '0')::integer"
	numberOfBatch  = "right(%s::text, 12)::integer"
	numberOfBuilt  = "right(%s, 39)::integer"

	received = `s.at, s.at, s.n, 1, 'delivery-' || s.n`
)

func ofPullRequests(insert string) relation {
	return relation{Place{kinds: pullRequestKinds, number: "number::integer"}, insert}
}

// besideHeads is ofPullRequests for rows that are read where the head of their pull request is.
func besideHeads(insert string) relation {
	r := ofPullRequests(insert)
	r.only = withHead
	return r
}

func ofCommits(kinds []Kind, column, insert string) relation {
	return relation{Place{kinds: kinds, only: withHead, number: fmt.Sprintf(numberOfCommit, column)}, insert}
}

func ofBatches(column, insert string) relation {
	return relation{Place{kinds: batchKinds, number: fmt.Sprintf(numberOfBatch, column)}, insert}
}

func ofRuns(insert string) relation {
	return relation{Place{kinds: deployKinds, number: "run_id::integer"}, insert}
}

// ofStagings is ofBatches for the rows of a staging, which takes its readers from its own members and not from its batch.
func ofStagings(column, insert string) relation {
	r := ofBatches(column, insert)
	r.listedAlone = true
	return r
}

func (r relation) limitedTo(only func(*Subject) bool) relation {
	r.only = only
	return r
}

func withHead(s *Subject) bool { return !s.Headless }

// relations holds a row of each kind that the relation can hold. The rows of delivery_changes and some of
// merge_window_events are written by triggers of the others.
var relations = map[string]relation{
	"branch_commits": ofCommits(deployKinds, "sha", `insert into branch_commits (repo, branch, sha, on_branch) select repo, 'main', commit, true from s`),
	"ci_check_map_heads": ofCommits([]Kind{NoPullRequest}, "commit_sha", `insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		select s.repo, m.id, s.commit, 1 from s join ci_check_maps m on m.repo = s.repo and m.commit_sha = s.commit`),
	"ci_check_maps": ofCommits(commitKinds, "commit_sha", `insert into ci_check_maps (repo, commit_sha, blob_sha, apps) select repo, commit, commit, '[]' from s`),
	"ci_check_runs": ofCommits(ciKinds, "head_sha", `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id,
			status, conclusion, html_url, started_at, completed_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select n, 1, repo, commit, 'unit', 1, 'github-actions', n, 'completed', 'success', 'https://github.com/' || repo || '/runs/' || n, at, at, `+received+` from s`),
	"ci_check_suites": ofCommits(ciKinds, "head_sha", `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			lists_pull_request, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select n, 1, repo, commit, 1, 'github-actions', 'completed', 'success', pull, at, `+received+` from s`),
	"ci_commit_statuses": ofCommits(ciKinds, "head_sha", `insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select repo, 1, commit, 'status', n, 'success', at, `+received+` from s`),
	"ci_merged_head_runs": {Place{kinds: pullRequestKinds, number: "pull_request"}, `insert into ci_merged_head_runs (repo, head_sha, check_key, name, check_run_id, status,
			conclusion, url, app_id, observed_at, pull_request, source)
		select repo, commit, 'unit', 'unit', n, 'completed', 'success', 'https://github.com/' || repo || '/runs/' || n, '1', at::text, n, 'read' from s`},
	"ci_workflow_jobs": ofCommits(ciKinds, "head_sha", `insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select n, repo, commit, n, 1, 'completed', 'success', `+received+` from s`),
	"ci_workflow_runs": ofCommits(ciKinds, "head_sha", `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion,
			updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select n, 1, n, repo, commit, '.github/workflows/ci.yml', 'pull_request', 'completed', 'success', at, `+received+` from s`),
	"commit_holds": ofCommits(ciKinds, "commit_sha", `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		select repo, commit, commit, true, at from s`),
	"commit_pull_reads": ofCommits(ciKinds, "sha", `insert into commit_pull_reads (repo, sha, not_before) select repo, commit, at from s`),
	"delivery_changes":  {Place{kinds: deployKinds, number: "ref::integer", from: "public.delivery_changes where repo like '%/%'"}, ""},
	"delivery_pull_requests": ofPullRequests(`insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, merge_commit_sha, issue_key, attribution_title_keys,
			attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
			attribution_title_only_keys, attribution_head_repo)
		select s.repo, s.n, s.title, s.url, 'octocat', s.at, case when s.merged then s.at end, case when s.merged then 'e' || right(s.commit, 39) end,
			coalesce(nullif(s.attributed, ''), picked.issue_key), words.title_keys, words.cites, words.branch_keys,
			words.none, words.none, words.none, words.title_only, words.head_repo
		from s left join lateral public.pull_request_item_pick(s.url, s.title_keys || s.body_keys, s.cites, s.branch_keys, '{}', s.repo, '{}', '{}', s.title_keys) picked on true
			left join lateral (select s.title_keys || s.body_keys as title_keys, s.title_keys as title_only, s.cites, s.branch_keys, '{}'::text[] as none, s.repo as head_repo
				where not s.unread) words on true`).limitedTo(func(s *Subject) bool { return !s.Unrecorded }),
	"delivery_run_jobs": ofRuns(`insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		select repo, n, 'production-release / apply', at, at, 'success' from s`),
	"delivery_run_warnings": ofRuns(`insert into delivery_run_warnings (repo, run_id, job_names, apply_step) select repo, n, '{production-release / apply}', 'step ' || n from s`),
	"delivery_runs": ofRuns(`insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, completed_at, conclusion, url, head_branch)
		select repo, n, case when pull then 'pr_checks' else 'deploy' end, case when pull then n end, commit, at, at, at, 'success',
			'https://github.com/' || repo || '/actions/runs/' || n, case when pull then branch else 'main' end from s`),
	"deploys": ofCommits(deployKinds, "commit_sha", `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
		select repo, program, commit, at, 'route', 'https://github.com/' || repo || '/actions/runs/' || n, '{"kind":"user","id":"carol"}' from s order by n`),
	"merge_bot_groups": ofBatches("id", `insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode)
		select repo, batch, at, n, 'base-' || n, members, cardinality(listed), leaves, 'print' from s`),
	"merge_bot_merges": ofStagings("staging", `insert into merge_bot_merges (repo, staging, action, main_before, intended_at, layers)
		select repo, batch, 'drained', 'base-' || n, at, members from s`),
	"merge_bot_outcomes": ofPullRequests(`insert into merge_bot_outcomes (repo, number, head, kind, ended_at) select repo, n, commit, 'landed', at from s`),
	"merge_bot_pull_request_claims": ofPullRequests(`insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, n, commit, at, coalesce(body_keys[1], ''), true from s`).limitedTo(withHead),
	"merge_bot_queue_reads": {
		Place{kinds: listKinds, number: fmt.Sprintf("(extract(epoch from read_at - '2026-12-01T00:00:00Z') + %d)::integer", FirstNumber)},
		`insert into merge_bot_queue_reads (repo, read_at, groups, entries)
			select repo, at, case when cardinality(listed) = 0 then '[]' else jsonb_build_array(jsonb_build_object('group_sha', built, 'entries', members)) end, members from s`,
	},
	"merge_bot_run_causes": {Place{kinds: batchKinds, number: "run::integer", listedAlone: true}, `insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
		select repo, n, 1, built, at, case when cardinality(listed) = 0 then 'unknown' else 'leaves' end, listed, '{}', false from s`},
	"merge_bot_staging_cancels": ofStagings("staging", `insert into merge_bot_staging_cancels (repo, staging, n, run, work) select repo, batch, 1, n, 'work-' || n from s`),
	"merge_bot_staging_left": ofPullRequests(`insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, told_at)
		select repo, batch, n, commit, coalesce(nullif(departure_owed, ''), issue), 'own_failure', n, 'test-' || n, case when departure_owed = '' then at end from s`),
	"merge_bot_staging_pushes": ofStagings("staging", `insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, run) select repo, batch, 1, 'staging/' || n, 'group', n from s`),
	"merge_bot_stagings": ofStagings("id", `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits, verdict, started_at, ended_at, told_members)
		select repo, batch, batch, 'base-' || n, members, built, '[]', case when staging_owed = '' then 'landed' else 'unknown' end, at, at + interval '1 second',
			case when staging_owed = '' then listed else '{}' end from s`),
	"merge_bot_tells": ofPullRequests(`insert into merge_bot_tells (repo, number, head, staging) select repo, n, commit, batch from s`).
		limitedTo(func(s *Subject) bool { return s.DepartureOwed == "" && s.StagingOwed == "" }),
	"merge_bot_tree_checks": {Place{kinds: listKinds, number: fmt.Sprintf(numberOfBatch, "id")}, `insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, verdict, state, intended_at, number)
		select repo, batch, case when pull then 'head' else 'merge_group' end, case when pull then commit else built end, 'refs/heads/' || branch, 'base-' || n,
			case when not pull then members end, 'runs_ci', 'done', at, case when pull then n else 0 end from s`},
	"merge_window_code_owners": ofCommits([]Kind{NoPullRequest}, "base_sha", `insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
		select repo, commit, '.github/CODEOWNERS', '* @owner-' || n, '', at from s`),
	"merge_window_events": {
		Place{kinds: slices.DeleteFunc(slices.Clone(listKinds), func(kind Kind) bool { return kind == ListsBothHoldsHidden }), number: "case when number = 0 then ltrim(head, '0')::integer else number end"},
		`insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
			select repo, case when pull then n else 0 end, commit, 'push', 'github', 'source-' || n, at, at, 'held', true, '[]', 'MERGEABLE' from s where pull or cardinality(listed) = 0`,
	},
	"merge_window_label_writes": ofPullRequests(`insert into merge_window_label_writes (repo, number, head, action, written_at, outcome) select repo, n, commit, 'add', at, 'written' from s`),
	"merge_window_merge_groups": {
		Place{kinds: groupKinds, number: fmt.Sprintf(numberOfBuilt, "head_sha")},
		`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, received_at)
			select s.repo, built, coalesce('refs/heads/gh-readonly-queue/main/pr-' || listed[1] || '-' || repeat('b', 40), ''), known.base_sha, at
			from s join merge_window_repositories known on known.repo = s.repo`,
	},
	"merge_window_repositories": ofCommits([]Kind{NoPullRequest}, "base_sha", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		select repo, 'main', commit, '{}', at from s`),
	"merge_window_stack_lending": {
		Place{kinds: []Kind{ClaimsHidden, ClaimsOpen, Unclaimed, ListsBothHoldsHidden}, number: "stack_number", only: func(s *Subject) bool { return s.Lender != 0 }},
		`insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
			select repo, listed[1], lower_issue, lender, lender_issue, n, 'main', at from s`,
	},
	"pull_request_attribution_moves": ofPullRequests(`insert into pull_request_attribution_moves (repo, number, from_key, to_key, source)
		select repo, n, null, nullif(issue, ''), case when issue = '' then 'none' else 'title_body' end from s`),
	"pull_request_event_window_checks": ofPullRequests(`insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks) select repo, n, commit, '{}', '{}' from s`),
	"pull_request_former_heads": ofPullRequests(`insert into pull_request_former_heads (repo, number, head_sha, event_at)
		select repo, n, 'f' || right(commit, 39), at from s where pull and not headless
		union all select s.repo, former.number, s.commit, s.at from s cross join lateral unnest(s.former_head_of) former(number)`).limitedTo(withHead),
	"pull_request_heads": ofPullRequests(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url,
			event_at, checked_at, opened_at, merged_at, merge_commit_sha, read_via)
		select s.repo, s.n, s.commit, s.branch, 'main', case when s.merged then 'merged' else 'open' end, coalesce(nullif(s.attributed, ''), picked.issue_key),
			case when s.attributed <> '' then 'external_link' else coalesce(picked.source, 'none') end, s.title, s.url, s.at, s.at, s.at,
			case when s.merged then s.at end, case when s.merged then 'e' || right(s.commit, 39) else '' end, nullif(s.read_through, '')
		from s left join lateral public.pull_request_item_pick(s.url, s.title_keys || s.body_keys, s.cites, s.branch_keys, '{}', s.repo, '{}', '{}', s.title_keys) picked on true`).limitedTo(withHead),
	"pull_request_link_reads":    besideHeads(`insert into pull_request_link_reads (repo, number, generation, due_at) select repo, n, n, at from s`),
	"pull_request_reads_owed":    ofPullRequests(`insert into pull_request_reads_owed (repo, number, reason, owed_at) select repo, n, 'failure', at from s`),
	"pull_request_reviews":       ofPullRequests(`insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) select repo, n, 'reviewer', n, 'APPROVED', commit, at from s`),
	"pull_request_window_checks": ofPullRequests(`insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) select repo, n, commit, '{}', '{}' from s`),
	"pull_request_window_facts":  ofPullRequests(`insert into pull_request_window_facts (repo, number, head_sha) select repo, n, commit from s`),
	"pull_request_window_files": ofPullRequests(`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		select repo, n, commit, 'main', array['file-' || n], '', at from s`),
	"workflow_task_pull_requests": ofPullRequests(`insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_branch)
		select repo, n, issue, 'fixture/' || n, branch from s`).
		limitedTo(func(s *Subject) bool { return s.Issue != "" }),
	"workflow_task_carried_heads": {
		Place{kinds: pullRequestKinds, number: "pull_request", only: func(s *Subject) bool { return s.Issue != "" }},
		`, launches as (
			insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			select issue, batch, 1, 'fixture/' || n, 'implementer', 0, 1, 'fixture-worker', batch from s
			returning issue_key, run_id
		), reports as (
			insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
			select s.batch, s.issue, s.batch, 1, 'fixture report', 'pass', s.commit, '{}'
			from s join launches l on l.issue_key = s.issue and l.run_id = s.batch
			returning id, issue_key
		)
		insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
		select s.issue, r.id, s.repo, s.n, 'main', repeat('b', 40), s.commit
		from s join reports r on r.id = s.batch and r.issue_key = s.issue`,
	},
	"repository_default_branches": {
		Place{kinds: []Kind{NoPullRequest}, number: "substring(default_branch from '[0-9]+$')::integer"},
		`insert into repository_default_branches (repo, default_branch, read_at)
			select repo, 'branch-' || n, at from s`,
	},
	"workflow_task_readiness_repositories": {
		Place{
			kinds: []Kind{NoPullRequest}, number: "ltrim(known.base_sha, '0')::integer",
			from: "public.workflow_task_readiness_repositories watched join public.merge_window_repositories known using (repo)",
		},
		`insert into workflow_task_readiness_repositories (repo) select repo from s`,
	},
}

var (
	storedPullRequests = []string{"pull_request_heads", "delivery_pull_requests", "pull_request_former_heads"}

	// storedAfterClaims are the other relations. Those of a group are stored at once, after the groups before it, from whose
	// rows and from the claims of the pull requests they take their keys. The first say which commits are on a default branch.
	storedAfterClaims = func() [][]string {
		branches := []string{"branch_commits", "merge_window_repositories"}
		first := []string{"ci_check_maps", "ci_workflow_runs", "delivery_runs", "merge_window_merge_groups"}
		second := []string{"merge_bot_stagings"}
		earlier := slices.Concat(storedPullRequests, branches, first, second)
		return [][]string{branches, first, second, slices.DeleteFunc(Relations(), func(name string) bool { return slices.Contains(earlier, name) })}
	}()
)

// BatchRelations are the relations whose rows list too many pull requests to store keys. No request reads one of them, and
// the server gives a reader the rows that the cases give it.
var BatchRelations = []string{"merge_bot_groups", "merge_bot_queue_reads"}

// Relations are the names of the relations that hold rows of the world.
func Relations() []string { return slices.Sorted(maps.Keys(relations)) }

func (w *World) held(place Place) []*Subject {
	return slices.DeleteFunc(slices.Clone(w.Subjects), func(s *Subject) bool {
		return !slices.Contains(place.kinds, s.Kind) || place.only != nil && !place.only(s) || place.project != "" && w.NamedBy[s.Repo] != ""
	})
}

// PlaceNamed answers a relation, or the events that EventPlaces names.
func PlaceNamed(name string) Place {
	if held, found := relations[name]; found {
		if held.from == "" {
			held.from = "public." + name
		}
		return held.Place
	}
	for _, event := range events {
		if event.name == name {
			return event.Place
		}
	}
	panic("storedrowstest: no rows are stored in " + name)
}

// Held are the numbers of the subjects that name holds a row of, in order.
func (w *World) Held(name string) []int {
	var numbers []int
	for _, subject := range w.held(PlaceNamed(name)) {
		numbers = append(numbers, subject.Number)
	}
	slices.Sort(numbers)
	return numbers
}

// NumbersSQL reads the number of each row that the current role gets of each place, as (place, number).
func NumbersSQL(names ...string) string {
	arms := make([]string, len(names))
	for index, name := range names {
		place := PlaceNamed(name)
		arms[index] = "select '" + name + "' as place, (" + place.number + ")::integer as number from " + place.from
	}
	return "select place, number from (" + strings.Join(arms, "\nunion all\n") + ") held order by place collate \"C\", number"
}
