//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	moveSecondLink = `update issue_external_links set issue_key = 'KEYCASE-3' where issue_key = 'KEYCASE-2'`

	pullRequestItemRows = `
		select 'review' as place, to_jsonb(t) as held from pull_request_reviews t where t.number = $1::int
		union all select 'workflow run', to_jsonb(t) from ci_workflow_runs t where t.run_id = $1::int
		union all select 'delivery run', to_jsonb(t) from delivery_runs t where t.run_id = $1::int
		union all select 'delivery run job', to_jsonb(t) from delivery_run_jobs t where t.run_id = $1::int
		union all select 'delivery run change', to_jsonb(t) from delivery_changes t where t.kind = 'run' and t.ref = $1::int::text`
)

var pullRequestItemPlaces = []string{"delivery run", "delivery run change", "delivery run job", "review", "workflow run"}

func seedItemRows(t *testing.T, database *Store, repository string, number int, commit string) {
	t.Helper()
	changeRow(t, database, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('acme/widgets', $1::int, 'carol', $1::int, 'APPROVED', $2, now())`, number, commit)
	seedItemRun(t, database, repository, number, commit)
	changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
		values ('acme/widgets', $1::int, 'pr_checks', $1::int, $2, now(), now(), 'https://github.com/acme/widgets/actions/runs/1')`, number, commit)
	changeRow(t, database, `insert into delivery_run_jobs (repo, run_id, name) values ('acme/widgets', $1, 'build')`, number)
}

func seedItemRun(t *testing.T, database *Store, repository string, run int, commit string) {
	t.Helper()
	changeRow(t, database, `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1::bigint, 1, $1::bigint, $2, $3, 'ci.yaml', 'pull_request', 'completed', now(), now(), now(), $1::bigint, 1, $1::bigint::text)`, run, repository, commit)
}

func seedItemHead(t *testing.T, database *Store, number int, commit, issue, source string) {
	t.Helper()
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
		values ('acme/widgets', $1, $2, 'work', 'open', $3, $4)`, number, commit, issue, source)
}

func linkItem(t *testing.T, database *Store, issue string, number int) {
	t.Helper()
	changeRow(t, database, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number))
}

func itemTargetsOf(t *testing.T, q Queryer, statement string, args ...any) map[string][][]string {
	t.Helper()
	rows, err := q.Query(t.Context(), `select stored.place, coalesce(stored.held -> 'target_project_keys', 'null'::jsonb) from (`+statement+`) stored`, args...)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string][][]string{}
	var place string
	var held []string
	if _, err := pgx.ForEachRow(rows, []any{&place, &held}, func() error {
		if held != nil {
			held = slices.Clone(held)
			slices.Sort(held)
		}
		targets[place] = append(targets[place], held)
		held = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return targets
}

func requireItemTargets(t *testing.T, q Queryer, when string, number int, want ...string) {
	t.Helper()
	held := itemTargetsOf(t, q, pullRequestItemRows, number)
	if places := slices.Sorted(maps.Keys(held)); !slices.Equal(places, pullRequestItemPlaces) {
		t.Fatalf("%s: pull request %d has rows of %v, want %v", when, number, places, pullRequestItemPlaces)
	}
	for _, place := range pullRequestItemPlaces {
		for _, targets := range held[place] {
			if (targets == nil) != (want == nil) || !slices.Equal(targets, want) {
				t.Errorf("%s: the %s of pull request %d targets %#v, want %#v", when, place, number, targets, want)
			}
		}
	}
}

func settleItems(t *testing.T, database *Store) {
	t.Helper()
	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func settleItemIn(t *testing.T, tx pgx.Tx, number int) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `select public.settle_pull_request_item_claim_marks('acme/widgets', $1)`, number); err != nil {
		t.Fatal(err)
	}
}

func TestItemClaimsReachEveryRowOfAPullRequestAndOutliveItsHead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedMoveIssues(t, database)
	seedItemHead(t, database, 1, "first", "KEYCASE-1", "external_link")
	seedItemRows(t, database, "Acme/Widgets", 1, "first")
	linkItem(t, database, "KEYCASE-1", 1)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "linked before its words are read", 1, "*", "SEEDA")
	changeRow(t, database, `insert into issue_external_links (issue_key, url, kind)
		values ('KEYCASE-2', 'https://github.com/acme/widgets/pull/1/files', 'url')`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "linked by a second issue", 1, "*", "SEEDA", "SEEDB")

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), moveSecondLink); err != nil {
		t.Fatal(err)
	}
	requireItemTargets(t, tx, "before the moved link's mark settles", 1, "*", "SEEDA", "SEEDB")
	settleItemIn(t, tx, 1)
	requireItemTargets(t, tx, "inside the move of the second link", 1, "*", "GAMMA", "SEEDA")
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireItemTargets(t, database.Pool, "after the move rolls back", 1, "*", "SEEDA", "SEEDB")
	changeRow(t, database, moveSecondLink)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "after the move commits", 1, "*", "GAMMA", "SEEDA")
	changeRow(t, database, `delete from issue_external_links where issue_key = 'KEYCASE-3'`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "after the second link is removed", 1, "*", "SEEDA")
	changeRow(t, database, `update pull_request_heads set head_ref = 'legion/KEYCASE-1', attribution_source = 'branch' where number = 1`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "linked still, once its own branch names its issue and its words are not read", 1, "*", "SEEDA")

	changeRow(t, database, `update pull_request_heads set state = 'closed' where number = 1; delete from pull_request_heads where number = 1`)
	changeRow(t, database, `update pull_request_reviews set state = 'DISMISSED'; update ci_workflow_runs set head_sha = head_sha;
		update delivery_runs set pr_number = pr_number; update delivery_run_jobs set run_id = run_id; update delivery_changes set ref = ref`)
	requireItemTargets(t, database.Pool, "restamped after its head is gone", 1, "*", "SEEDA")
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "linked with no head and no words read", 1, "*", "SEEDA")
	changeRow(t, database, `delete from issue_external_links where issue_key = 'KEYCASE-1'`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "held by the issue its removed head named", 1, "SEEDA")
	seedItemRun(t, database, "acme/widgets", 11, "first")
	changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('Acme/Widgets', 1, 'Work', 'https://github.com/acme/widgets/pull/1', 'carol', 'KEYCASE-4')`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "attributed by a delivery record with no head", 1, "*", "BETA", "SEEDA")
	late := itemTargetsOf(t, database.Pool, `select 'late run' as place, to_jsonb(t) as held from ci_workflow_runs t where t.run_id = 11`)["late run"]
	if len(late) != 1 || !slices.Equal(late[0], []string{"*", "BETA", "SEEDA"}) {
		t.Errorf("a run stored after its head was gone targets %v, want the unread marker, BETA and SEEDA", late)
	}
	changeRow(t, database, `delete from delivery_pull_requests`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "after its unread delivery record is gone too", 1, "*", "SEEDA")

	seedItemHead(t, database, 1, "second", "KEYCASE-3", "branch")
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "reopened for another issue at another commit, its words not read", 1, "GAMMA", "SEEDA")
	changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('Acme/Widgets', 1, 'Work', 'https://github.com/acme/widgets/pull/1', 'carol', 'KEYCASE-3')`)
	changeRow(t, database, `update delivery_pull_requests set `+wordsNamingNothing)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "with the words that its delivery row holds, which prove no whole read", 1, "GAMMA", "SEEDA")
	readWords(t, database, "acme/widgets", 1, "")
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "once the words of the reopened pull request are read", 1, "GAMMA")
}

func TestAnUnreadItemKeepsRequiringEveryProjectWithoutItsHead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedItemHead(t, database, 2, "unread", "KEYCASE-1", "external_link")
	linkItem(t, database, "KEYCASE-1", 2)
	changeRow(t, database, `delete from pull_request_heads where number = 2`)
	settleItems(t, database)
	seedItemRows(t, database, "acme/widgets", 2, "unread")
	requireItemTargets(t, database.Pool, "stored after the head is gone", 2, "*", "SEEDA")
}

func TestADeliveryRecordAloneHoldsItsRowsToItsClaims(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedItemRows(t, database, "acme/widgets", 3, "delivered")
	changeRow(t, database, `delete from ci_workflow_runs`)
	changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('Acme/Widgets', 3, 'Work', 'https://github.com/acme/widgets/pull/3', 'carol', 'KEYCASE-1')`)
	linkItem(t, database, "KEYCASE-1", 3)
	settleItems(t, database)
	const rows = pullRequestItemRows + `
		union all select 'logged change', to_jsonb(t) from delivery_changes t where t.kind = 'pull_request' and t.ref = $1::int::text`
	require := func(when string, changes int, want ...string) {
		t.Helper()
		held := itemTargetsOf(t, database.Pool, rows, 3)
		if len(held) != 5 || len(held["logged change"]) != changes {
			t.Fatalf("%s: rows of %v with %d logged changes, want five kinds and %d", when, slices.Sorted(maps.Keys(held)), len(held["logged change"]), changes)
		}
		for place, stored := range held {
			for _, targets := range stored {
				for _, project := range want {
					if !slices.Contains(targets, project) {
						t.Errorf("%s: a %s targets %#v without %s", when, place, targets, project)
					}
				}
			}
		}
	}
	require("with the delivery row alone", 1, "*", "SEEDA")
	changeRow(t, database, `delete from delivery_pull_requests`)
	changeRow(t, database, `update delivery_changes set ref = ref; update delivery_runs set pr_number = pr_number; update pull_request_reviews set number = number`)
	require("after the delivery row is gone", 2, "*", "SEEDA")
	settleItems(t, database)
	require("after the removal settles", 2, "*", "SEEDA")
}

// A logged change follows the pull request that it is about where the pull request, its run and the change spell their
// repository in different capitals, and where the only claim is a link that a person wrote with .git at the end.
func TestALoggedChangeFollowsItsPullRequestInAnySpelling(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for index, spelled := range []struct{ pullRequest, run, change string }{
		{"ACME/Widgets", "Acme/widgets", "acme/widgets"},
		{"acme/widgets", "ACME/WIDGETS", "Acme/Widgets"},
	} {
		number := 21 + index
		changeRow(t, database, `insert into issue_external_links (issue_key, url, kind) values ('KEYCASE-1', $1, 'url')`,
			fmt.Sprintf("https://github.com/Acme/Widgets.git/pull/%d", number))
		changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state) values ($1, $2, 'spelled', 'work', 'open')`,
			spelled.pullRequest, number)
		changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
			values ($1, $2::int, 'pr_checks', $2::int, 'unknown', now(), now(), 'https://github.com/acme/widgets/actions/runs/1')`, spelled.run, number)
		for _, kind := range []string{"pull_request", "run", "run_job"} {
			changeRow(t, database, `insert into delivery_changes (kind, repo, ref) values ($1, $2, $3)`, kind, spelled.change, fmt.Sprint(number))
		}
		settleItems(t, database)
		const logged = `select t.kind as place, to_jsonb(t) as held from delivery_changes t where t.repo = $1 and t.ref = $2`
		require := func(when string) {
			t.Helper()
			held := itemTargetsOf(t, database.Pool, logged, spelled.change, fmt.Sprint(number))
			for _, kind := range []string{"pull_request", "run", "run_job"} {
				if targets := held[kind]; len(targets) != 1 || !slices.Equal(targets[0], []string{"*", "SEEDA"}) {
					t.Errorf("%s: a change of the kind %s in %s, of a pull request in %s, targets %#v, want the unread marker and SEEDA", when, kind, spelled.change, spelled.pullRequest, targets)
				}
			}
		}
		require("after the claims pass their keys on")
		changeRow(t, database, `delete from delivery_changes where repo = $1 and ref = $2`, spelled.change, fmt.Sprint(number))
		for _, kind := range []string{"pull_request", "run", "run_job"} {
			changeRow(t, database, `insert into delivery_changes (kind, repo, ref) values ($1, $2, $3)`, kind, spelled.change, fmt.Sprint(number))
		}
		require("logged after the claims are settled")
	}
}

func TestACommitReadThroughAForkTakesItsPullRequestsClaims(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedMoveIssues(t, database)
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source, read_via)
		values ('acme/widgets', 4, 'forked', 'work', 'open', 'KEYCASE-1', 'branch', 'Forker/Widgets')`)
	seedItemRun(t, database, "forker/widgets", 4, "forked")
	seedItemRun(t, database, "other/widgets", 5, "forked")
	settleItems(t, database)
	require := func(when, want string) {
		t.Helper()
		held := itemTargetsOf(t, database.Pool, `select t.repo as place, to_jsonb(t) as held from ci_workflow_runs t`)
		if got := held["forker/widgets"]; len(got) != 1 || !slices.Equal(got[0], []string{want}) {
			t.Errorf("%s: the fork's run targets %v, want %s", when, got, want)
		}
		if got := held["other/widgets"]; len(got) != 1 || got[0] == nil || len(got[0]) != 0 {
			t.Errorf("%s: a run of an unrelated repository targets %#v, want none", when, got)
		}
	}
	require("while the head is read through the fork", "SEEDA")
	changeRow(t, database, `update pull_request_heads set head_sha = 'moved', read_via = null where number = 4`)
	settleItems(t, database)
	changeRow(t, database, `update ci_workflow_runs set head_sha = head_sha`)
	require("after the head is read elsewhere", "SEEDA")
	changeRow(t, database, `update pull_request_heads set issue_key = 'KEYCASE-4' where number = 4`)
	settleItems(t, database)
	require("after the pull request moves to another issue", "BETA")
}

func TestAnUnfilledItemLeavesItsRowsUnknownUnlessTheyRequireEveryProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedItemHead(t, database, 6, "read", "KEYCASE-1", "branch")
	seedItemHead(t, database, 7, "waiting", "KEYCASE-1", "external_link")
	linkItem(t, database, "KEYCASE-1", 7)
	seedItemRows(t, database, "acme/widgets", 6, "read")
	seedItemRows(t, database, "acme/widgets", 7, "waiting")
	settleItems(t, database)
	empty := func(table, rows string) {
		t.Helper()
		changeRow(t, database, fmt.Sprintf(`alter table %[1]s disable trigger user; update %[1]s set target_project_keys = null where %[2]s;
			alter table %[1]s enable trigger user`, table, rows))
	}
	stampAgain := func() {
		t.Helper()
		changeRow(t, database, `update pull_request_reviews set number = number; update ci_workflow_runs set head_sha = head_sha; update delivery_runs set pr_number = pr_number`)
	}
	empty("pull_request_heads", "true")
	stampAgain()
	requireItemTargets(t, database.Pool, "beside an unfilled head", 6, "SEEDA")
	requireItemTargets(t, database.Pool, "unread beside an unfilled head", 7, "*", "SEEDA")

	empty("pull_request_items", "number = 6")
	empty("pull_request_item_heads", "number = 6")
	stampAgain()
	requireItemTargets(t, database.Pool, "of an unfilled item", 6)
	changeRow(t, database, `insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at) values
		('acme/widgets', 6, 'NONE-1', 7, 'NONE-2', 1, 'main', now()), ('acme/widgets', 6, 'NONE-1', 8, 'NONE-2', 2, 'main', now())`)
	contentWant(t, database, `select string_agg(concat_ws(' ', lender_pr, coalesce(target_project_keys::text, 'unknown')), ', ' order by lender_pr) from merge_window_stack_lending`,
		"7 {*,SEEDA}, 8 unknown")
}

func TestTreeCheckMembersOfAnyShapeKeepTheirPullRequests(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedItemHead(t, database, 8, "member", "KEYCASE-1", "branch")
	changeRow(t, database, `delete from pull_request_heads where number = 8`)
	settleItems(t, database)
	for index, check := range []struct {
		members string
		want    []string
	}{
		{`[{"number": 8}]`, []string{"SEEDA"}},
		{`[{"number": "8"}, {"number": "none"}, {"number": 8.5}]`, []string{"SEEDA"}},
		{`[{"number": 99999999999999999999}, 8, "8", null, [8]]`, []string{}},
		{`{"number": 8}`, []string{}},
		{`"8"`, []string{}},
		{`null`, []string{}},
	} {
		id := fmt.Sprintf("96000000-0000-4000-8000-%012d", index+1)
		changeRow(t, database, `insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state)
			values ('acme/widgets', $1::text::uuid, 'merge_group', $1::text, 'refs/heads/queue', 'base', $2::jsonb, 'binding')`, id, check.members)
		held := itemTargetsOf(t, database.Pool, `select 'check' as place, to_jsonb(t) as held from merge_bot_tree_checks t where t.id = $1::uuid`, id)["check"]
		if len(held) != 1 || held[0] == nil || !slices.Equal(held[0], check.want) {
			t.Errorf("a check of the members %s targets %#v, want %v", check.members, held, check.want)
		}
	}
}

// TestARowFollowsTheItemThatItsSpellingNames stores the same rows under three spellings of a repository, once before and once
// after two pull requests of one number and commit. One .git comes off a spelling, so the third names the second pull request.
func TestARowFollowsTheItemThatItsSpellingNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	spellings := []struct{ repository, project string }{
		{"acme/widgets", "SEEDA"},
		{"acme/widgets.git", "SEEDA"},
		{"acme/widgets.git.git", "SEEDB"},
	}
	storeRows := func(number int, commit string) {
		t.Helper()
		for index, spelled := range spellings {
			id := 10*number + index
			changeRow(t, database, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
				values ($1, $2, 'carol', $3, 'APPROVED', $4, now())`, spelled.repository, number, id, commit)
			seedItemRun(t, database, spelled.repository, id, commit)
			changeRow(t, database, `insert into delivery_changes (kind, repo, ref) values ('pull_request', $1, $2)`, spelled.repository, fmt.Sprint(number))
			changeRow(t, database, `insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state)
				values ($1, $2::text::uuid, 'merge_group', $2::text, 'refs/heads/queue', 'base', jsonb_build_array(jsonb_build_object('number', $3::int)), 'binding')`,
				spelled.repository, fmt.Sprintf("97000000-0000-4000-8000-%012d", id), number)
			changeRow(t, database, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, ended_at)
				values ($1, gen_random_uuid(), gen_random_uuid(), 'base', jsonb_build_array(jsonb_build_object('number', $2::int)), '[]', now())`, spelled.repository, number)
		}
	}
	storePullRequests := func(number int, commit string) {
		t.Helper()
		for _, stored := range []struct{ repository, issue string }{{"Acme/Widgets", "KEYCASE-1"}, {"acme/widgets.git.git", "KEYCASE-2"}} {
			changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
				values ($1, $2, $3, 'work', 'open', $4, 'branch')`, stored.repository, number, commit, stored.issue)
		}
		settleItems(t, database)
	}
	const rows = `
		select 'review ' || t.repo as place, to_jsonb(t) as held from pull_request_reviews t where t.number = $1::int
		union all select 'workflow run ' || t.repo, to_jsonb(t) from ci_workflow_runs t where t.run_id / 10 = $1::int
		union all select 'logged change ' || t.repo, to_jsonb(t) from delivery_changes t where t.kind = 'pull_request' and t.ref = $1::int::text
		union all select 'tree check ' || t.repo, to_jsonb(t) from merge_bot_tree_checks t where t.members @> jsonb_build_array(jsonb_build_object('number', $1::int))
		union all select 'staging ' || t.repo, to_jsonb(t) from merge_bot_stagings t where t.members @> jsonb_build_array(jsonb_build_object('number', $1::int))`
	require := func(when string, number int) {
		t.Helper()
		held := itemTargetsOf(t, database.Pool, rows, number)
		for _, spelled := range spellings {
			for _, kind := range []string{"review", "workflow run", "logged change", "tree check", "staging"} {
				if targets := held[kind+" "+spelled.repository]; len(targets) != 1 || !slices.Equal(targets[0], []string{spelled.project}) {
					t.Errorf("%s: the %s in %s targets %#v, want %s alone", when, kind, spelled.repository, targets, spelled.project)
				}
			}
		}
	}
	storeRows(51, "early")
	storePullRequests(51, "early")
	require("stored before the pull requests", 51)
	storePullRequests(52, "late")
	storeRows(52, "late")
	require("stored after the pull requests", 52)
}

func TestACommitReadThroughARepositoryTakesItsClaimsInEachSpelling(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source, read_via)
		values ('acme/widgets', 4, 'forked', 'work', 'open', 'KEYCASE-1', 'branch', 'Forker/Widgets.git')`)
	want := map[string][]string{"forker/widgets": {"SEEDA"}, "forker/widgets.git": {"SEEDA"}, "forker/widgets.git.git": {}}
	for index, repository := range slices.Sorted(maps.Keys(want)) {
		seedItemRun(t, database, repository, index+1, "forked")
	}
	settleItems(t, database)
	for _, when := range []string{"once the item passes its claims on", "once the runs are stamped again"} {
		held := itemTargetsOf(t, database.Pool, `select t.repo as place, to_jsonb(t) as held from ci_workflow_runs t`)
		for repository, targets := range want {
			if got := held[repository]; len(got) != 1 || got[0] == nil || !slices.Equal(got[0], targets) {
				t.Errorf("%s: the run of %s targets %#v, want %v", when, repository, got, targets)
			}
		}
		changeRow(t, database, `update ci_workflow_runs set head_sha = head_sha`)
	}
}

// TestACommitThatNoItemHoldsYetLeavesEachSpellingUnread settles nothing, so the words of a staging of the commit count as
// unread by the stored pull request alone.
func TestACommitThatNoItemHoldsYetLeavesEachSpellingUnread(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source, read_via) values
		('Acme/Widgets.git', 61, 'opened', 'work', 'open', 'KEYCASE-1', 'branch', null),
		('acme/parent', 62, 'through', 'work', 'open', 'KEYCASE-1', 'branch', 'Acme/Widgets.git')`)
	changeRow(t, database, `insert into pull_request_former_heads (repo, number, head_sha) values ('Acme/Widgets.git', 61, 'replaced')`)
	for _, commit := range []string{"opened", "through", "replaced"} {
		for _, spelled := range []struct{ repository, unread string }{{"acme/widgets", "true"}, {"acme/widgets.git", "true"}, {"acme/widgets.git.git", "false"}} {
			changeRow(t, database, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
				values ($1, gen_random_uuid(), gen_random_uuid(), 'base', '[]', '[]', $2, now())`, spelled.repository, commit)
			var unread string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(words_unread::text, 'no key') from merge_bot_stagings where repo = $1 and sha = $2`,
				spelled.repository, commit).Scan(&unread); err != nil {
				t.Fatal(err)
			}
			if unread != spelled.unread {
				t.Errorf("a staging of the commit %s in %s has unread words: %s, want %s", commit, spelled.repository, unread, spelled.unread)
			}
		}
	}
}

// TestAChangedItemSearchesForItsRowsUnderEachSpelling plants rows of many repositories: with few, a search by the number
// or the commit alone costs the planner no more.
func TestAChangedItemSearchesForItsRowsUnderEachSpelling(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;
			insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
				select n, 1, 'acme/planted-' || n % 200, md5(n::text), now(), now(), n, 1, n::text, true from generate_series(1, 4000) n;
			insert into pull_request_former_heads (repo, number, head_sha)
				select 'acme/planted-' || n % 200, n, md5(n::text) from generate_series(1, 4000) n`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `analyze ci_workflow_runs, pull_request_former_heads`)
	planner := newPropagationPlanner(t, database)
	for child, edge := range map[string]RowSecurityParent{
		"ci_workflow_runs":          targetOf(t, "ci_workflow_runs", "pull_request_item_heads", ""),
		"pull_request_former_heads": targetOf(t, "pull_request_former_heads", "pull_request_items", ""),
	} {
		unsearched := func(left string) (planned int, problems []string) {
			t.Helper()
			for _, lookup := range installedPropagationLookups(t, database) {
				if lookup.source != edge.Table || lookup.child != child || lookup.upper != "" {
					continue
				}
				planned++
				statement := strings.ReplaceAll(lookup.sql, left, "")
				statement = propagationRow.ReplaceAllString(statement, "($$1).*")
				if !lookup.update {
					statement = "select" + strings.TrimPrefix(statement, "perform")
				}
				plan := explaintest.GenericPlan(t, t.Context(), planner.session, "spelled_lookup", statement,
					[]string{"public." + lookup.source}, []string{"null"}, "set local enable_seqscan = off")
				problems = append(problems, planner.unsearched(t, plan, "t", changedRowColumn, "repo", "read_via")...)
			}
			return planned, problems
		}
		if planned, problems := unsearched(""); planned == 0 || len(problems) != 0 {
			t.Errorf("%d lookups of a changed %s read %s, and these search no index for it:\n%s", planned, edge.Table, child, strings.Join(problems, "\n"))
		}
		if _, problems := unsearched(edge.Lookup + " and "); len(problems) == 0 {
			t.Errorf("the check passes the lookups of %s without the spellings of the repository", child)
		}
	}
}

func TestRepositoryRowsKeepPositiveInt32PullRequestClaims(t *testing.T) {
	t.Parallel()
	for _, producer := range []string{"installed-80713", "renderer"} {
		t.Run(producer, func(t *testing.T) {
			t.Parallel()
			database := openRepositories(t)
			if producer == "renderer" {
				for _, table := range []string{"delivery_changes", "merge_bot_stagings"} {
					rendered, err := RowSecurityClasses.stampSQL(table)
					if err != nil {
						t.Fatal(err)
					}
					changeRow(t, database, rendered)
				}
				rendered, err := RowSecurityClasses.propagateSQL("pull_request_items", activePropagationTables(RowSecurityClasses))
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, rendered)
			}
			read := func(t *testing.T, table, repo, ref string, id string, wantTargets []string, wantRequired, wantUnread bool) {
				t.Helper()
				var got string
				const columns = `concat_ws(' ', coalesce(target_project_keys::text, 'null'),
					coalesce(source_rule_required::text, 'null'), coalesce(words_unread::text, 'null'))`
				statement, args := "select "+columns+` from delivery_changes
					where kind = 'pull_request' and repo = $1 and ref = $2 order by seq limit 1`, []any{repo, ref}
				if table == "merge_bot_stagings" {
					statement, args = "select "+columns+` from merge_bot_stagings where id = $1::uuid`, []any{id}
				}
				if err := database.Pool.QueryRow(t.Context(), statement, args...).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if want := fmt.Sprintf("{%s} %t %t", strings.Join(wantTargets, ","), wantRequired, wantUnread); got != want {
					t.Errorf("%s %s#%s holds %q, want %q", table, repo, ref, got, want)
				}
			}
			staging := func(t *testing.T, repo, members string) string {
				t.Helper()
				var id string
				if err := database.Pool.QueryRow(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, ended_at)
					values ($1, gen_random_uuid(), gen_random_uuid(), 'base', $2::jsonb, '[]', now()) returning id::text`, repo, members).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			for _, number := range []int{1, 999999999, 1000000000, 2147483647} {
				t.Run(fmt.Sprint(number), func(t *testing.T) {
					for _, claim := range []struct{ name, repo, issue, project string }{
						{"readable", "acme/int32-readable", "VISA-1", "VISA"},
						{"hidden", "acme/int32-hidden", "HIDE-1", "HIDE"},
					} {
						t.Run(claim.name, func(t *testing.T) {
							ref := fmt.Sprint(number)
							members := `[{"number":` + ref + `}]`
							changeRow(t, database, `insert into delivery_changes (kind, repo, ref) values ('pull_request', $1, $2)`, claim.repo, ref)
							id := staging(t, claim.repo, members)
							read(t, "delivery_changes", claim.repo, ref, "", []string{}, true, true)
							read(t, "merge_bot_stagings", claim.repo, ref, id, []string{}, true, true)
							storePullRequest(t, database, claim.repo, number, claim.issue, false)
							read(t, "delivery_changes", claim.repo, ref, "", []string{claim.project}, false, false)
							read(t, "merge_bot_stagings", claim.repo, ref, id, []string{claim.project}, false, false)
							changeRow(t, database, `delete from delivery_changes where kind = 'pull_request' and repo = $1 and ref = $2`, claim.repo, ref)
							changeRow(t, database, `insert into delivery_changes (kind, repo, ref) values ('pull_request', $1, $2)`, claim.repo, ref)
							id = staging(t, claim.repo, members)
							read(t, "delivery_changes", claim.repo, ref, "", []string{claim.project}, false, false)
							read(t, "merge_bot_stagings", claim.repo, ref, id, []string{claim.project}, false, false)
						})
					}
				})
			}
			const repo = "acme/int32-readable"
			for _, invalid := range []struct{ name, ref, member string }{
				{"overflow", "2147483648", "2147483648"},
				{"very-long", strings.Repeat("9", 1024), strings.Repeat("9", 1024)},
				{"plus", "+1000000000", `"+1000000000"`},
				{"leading-zero", "01000000000", `"01000000000"`},
				{"leading-space", " 1000000000", `" 1000000000"`},
				{"trailing-space", "1000000000 ", `"1000000000 "`},
				{"fraction", "1000000000.0", "1000000000.0"},
				{"exponent-text", "1e9", `"1e9"`},
				{"string", `"1000000000"`, `"1000000000"`},
				{"zero", "0", "0"},
				{"negative", "-1", "-1"},
			} {
				t.Run(invalid.name, func(t *testing.T) {
					changeRow(t, database, `insert into delivery_changes (kind, repo, ref) values ('pull_request', $1, $2)`, repo, invalid.ref)
					id := staging(t, repo, "[]")
					changeRow(t, database, `update merge_bot_stagings set members = $2::jsonb where id = $1::uuid`,
						id, `[{"number":`+invalid.member+`}]`)
					read(t, "delivery_changes", repo, invalid.ref, "", []string{}, true, false)
					read(t, "merge_bot_stagings", repo, invalid.ref, id, []string{}, true, invalid.name != "zero")
				})
			}
			t.Run("missing-item-locks", func(t *testing.T) {
				for _, number := range []int{1, 999999999, 1000000000, 2147483647} {
					t.Run(fmt.Sprint(number), func(t *testing.T) {
						inRolledBack(t, database, func(tx pgx.Tx) {
							const missingRepo = "acme/int32-missing"
							ownerExec(t, tx, `insert into delivery_changes (kind, repo, ref) values ('pull_request', $1, $2)`, missingRepo, fmt.Sprint(number))
							for _, repo := range []string{missingRepo, missingRepo + "-other"} {
								var free bool
								if err := database.Pool.QueryRow(t.Context(),
									fmt.Sprintf("select pg_try_advisory_xact_lock(%d, %s)", ValueLockNamespace,
										ValueLockKey("pull_request_items", "$1::text || '#' || $2::integer")), repo, number).Scan(&free); err != nil {
									t.Fatal(err)
								}
								if wantFree := repo != missingRepo; free != wantFree {
									t.Errorf("beside the uncommitted change of %s#%d, the item lock of %s is free: %t, want %t",
										missingRepo, number, repo, free, wantFree)
								}
							}
						})
					})
				}
			})
		})
	}
}

func targetOnlyRelations(classes RowSecurityList) []string {
	return slices.DeleteFunc(stampedRelations(classes), func(name string) bool { return !classes[name].TargetOnly })
}
