package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	repositoryItemClaimsVersion = 20261226234600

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
	requireItemTargets(t, database.Pool, "once its own branch names its issue", 1, "SEEDA")

	changeRow(t, database, `update pull_request_heads set state = 'closed' where number = 1; delete from pull_request_heads where number = 1`)
	changeRow(t, database, `update pull_request_reviews set state = 'DISMISSED'; update ci_workflow_runs set head_sha = head_sha;
		update delivery_runs set pr_number = pr_number; update delivery_run_jobs set run_id = run_id; update delivery_changes set ref = ref`)
	requireItemTargets(t, database.Pool, "restamped after its head is gone", 1, "SEEDA")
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
	for _, stage := range []struct {
		name     string
		version  int
		retained bool
	}{
		{"graph stage with its head", 20261225204641, false},
		{"newest schema without its head", latestVersion, true},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, stage.version)
			seedContentProjects(t, database)
			seedItemHead(t, database, 8, "member", "KEYCASE-1", "branch")
			if stage.retained {
				changeRow(t, database, `delete from pull_request_heads where number = 8`)
				settleItems(t, database)
			}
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
		})
	}
}

func TestStoredPullRequestsTakeTheirItemClaimsInTheKeyFill(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, repositoryItemClaimsVersion-1)
	seedContentProjects(t, database)
	seedItemHead(t, database, 1, "stored", "KEYCASE-1", "external_link")
	seedItemHead(t, database, 3, "renamed", "KEYCASE-1", "external_link")
	seedItemRows(t, database, "acme/widgets", 1, "stored")
	seedItemRows(t, database, "acme/widgets", 2, "delivered")
	changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('acme/widgets', 2, 'Work', 'https://github.com/acme/widgets/pull/2', 'carol', 'KEYCASE-1')`)
	linkItem(t, database, "KEYCASE-2", 1)
	linkItem(t, database, "KEYCASE-2", 2)
	filled := []string{"pull_request_heads", "delivery_pull_requests", "pull_request_reviews", "ci_workflow_runs", "delivery_runs", "delivery_run_jobs", "delivery_changes"}
	for _, table := range filled {
		changeRow(t, database, fmt.Sprintf(`alter table %[1]s disable trigger user;
			update %[1]s set target_project_keys = null, target_owner_required = null, target_parties = null;
			alter table %[1]s enable trigger user`, table))
	}
	migrateAbove(t, database, repositoryItemClaimsVersion-1, latestVersion)
	changeRow(t, database, `update pull_request_heads set title = 'An earlier build renames it' where number = 3`)
	settleItems(t, database)
	renamed := itemTargetsOf(t, database.Pool, `select 'renamed head' as place, to_jsonb(t) as held from pull_request_heads t where t.number = 3`)["renamed head"]
	if len(renamed) != 1 || !slices.Equal(renamed[0], []string{"*", "SEEDA"}) {
		t.Fatalf("the earlier writer's head targets %v, want the unread marker and SEEDA", renamed)
	}
	if held := itemTargetsOf(t, database.Pool, pullRequestItemRows, 2)["delivery run"]; len(held) != 1 || slices.Contains(held[0], "SEEDB") {
		t.Fatalf("the run of pull request 2 targets %v before the fill, so the fill would prove nothing", held)
	}

	fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool {
		return !slices.Contains(filled, fill.table) || fill.progress != "" && !strings.HasSuffix(fill.progress, "_item_claims")
	})
	for range 2 {
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
			t.Fatal(err)
		}
		requireItemTargets(t, database.Pool, "filled with its head", 1, "*", "SEEDA", "SEEDB")
		for place, held := range itemTargetsOf(t, database.Pool, pullRequestItemRows, 2) {
			want := []string{"*", "SEEDA", "SEEDB"}
			if place == "workflow run" {
				want = []string{}
			}
			if len(held) != 1 || held[0] == nil || !slices.Equal(held[0], want) {
				t.Errorf("filled with its delivery row alone, the %s of pull request 2 targets %#v, want %v", place, held, want)
			}
		}
		for _, fill := range fills {
			record := readKeyFill(t, database, cmp.Or(fill.progress, fill.table))
			if !record.done || fill.progress != "" && record.filled != 1 {
				t.Errorf("%s %s filled %d rows, done=%t; want it done, and one row for the claims", fill.table, fill.progress, record.filled, record.done)
			}
		}
	}
}

func targetOnlyRelations(classes RowSecurityList) []string {
	return slices.DeleteFunc(stampedRelations(classes), func(name string) bool { return !classes[name].TargetOnly })
}

func changedDefinitions(t *testing.T, tx pgx.Tx, sql string) []string {
	t.Helper()
	read := func() map[string]string {
		t.Helper()
		rows, err := tx.Query(t.Context(), `
			select 'function public.' || p.proname || '()', pg_get_functiondef(p.oid) from pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname ~ '_row_security_(stamp|propagate)$'
			union all
			select 'trigger ' || g.tgname || ' on public.' || c.relname, pg_get_triggerdef(g.oid) from pg_trigger g join pg_class c on c.oid = g.tgrelid
			where c.relnamespace = 'public'::regnamespace and g.tgname ~ '^zz_row_security_'`)
		if err != nil {
			t.Fatal(err)
		}
		definitions := map[string]string{}
		var object, definition string
		if _, err := pgx.ForEachRow(rows, []any{&object, &definition}, func() error {
			definitions[object] = definition
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return definitions
	}
	before := read()
	if _, err := tx.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
	after := read()
	changed := map[string]bool{}
	for _, object := range slices.Concat(slices.Collect(maps.Keys(before)), slices.Collect(maps.Keys(after))) {
		if before[object] != after[object] {
			changed[object] = true
		}
	}
	return slices.Sorted(maps.Keys(changed))
}

func TestTheItemStageInstallsEveryFunctionThatItsClaimsChange(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, repositoryRowsVersion-1)
	installed, err := rowSecuritySQL(joinedMigrationRegistry, targetOnlyRelations(joinedMigrationRegistry))
	if err != nil {
		t.Fatal(err)
	}
	shared, err := rowSecuritySQL(repositoryItemBaseRegistry, targetOnlyRelations(repositoryItemBaseRegistry))
	if err != nil {
		t.Fatal(err)
	}
	statements, err := RowSecurityRepositoryItemStatements()
	if err != nil {
		t.Fatal(err)
	}
	_, down, err := RowSecurityRepositoryItemsSQL()
	if err != nil {
		t.Fatal(err)
	}
	reverted := func(use func(tx pgx.Tx)) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		use(tx)
	}
	reverted(func(tx pgx.Tx) {
		if changed := changedDefinitions(t, tx, installed.Stamps); len(changed) != 0 {
			t.Errorf("the migrations leave %v other than the registry renders them", changed)
		}
	})

	const omitted = "function public.delivery_run_jobs_row_security_stamp()"
	at := slices.IndexFunc(statements, func(statement RowSecurityStatement) bool { return statement.Object == omitted })
	if at < 0 {
		t.Fatalf("the item stage does not change %s, which takes a run's targets", omitted)
	}
	reverted(func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), statements[at].Down); err != nil {
			t.Fatal(err)
		}
		if changed := changedDefinitions(t, tx, installed.Stamps); !slices.Equal(changed, []string{omitted}) {
			t.Errorf("without one recipient the comparison finds %v, want it alone", changed)
		}
	})

	var want []string
	for _, statement := range statements {
		if !strings.HasPrefix(statement.Object, "columns of ") {
			want = append(want, statement.Object)
		}
	}
	slices.Sort(want)
	reverted(func(tx pgx.Tx) {
		if reversed := changedDefinitions(t, tx, down); !slices.Equal(reversed, want) {
			t.Errorf("the reverse changes %v, want each changed function and trigger %v", reversed, want)
		}
		if changed := changedDefinitions(t, tx, shared.Stamps); len(changed) != 0 {
			t.Errorf("the reverse leaves %v other than the shared stages install them", changed)
		}
	})
}

func TestTheSharedStagesRenderTheSameWithTheItemClaims(t *testing.T) {
	original := cloneRowSecurityClasses(RowSecurityClasses)
	t.Cleanup(func() {
		clear(RowSecurityClasses)
		maps.Copy(RowSecurityClasses, original)
	})
	stages := map[string]func() (string, error){
		"content":            RowSecurityContentSQL,
		"graph":              RowSecurityGraphSQL,
		"live":               RowSecurityLiveSQL,
		"document revisions": RowSecurityDocumentRevisionsSQL,
		"search maintenance": func() (string, error) { return RowSecurityClasses.stampSQL("search_coverage_issues") },
		"issue sessions":     func() (string, error) { return RowSecurityIssueSessionsSQL(contentFinalRegistry()) },
		"session tuples":     func() (string, error) { return RowSecuritySessionTuplesSQL(contentFinalRegistry()) },
		"delivery":           func() (string, error) { return RowSecuritySettledDeliverySQL(deliveryMigrationRegistry) },
		"repository mapping": func() (string, error) { return RowSecurityRepositoryMappingSQL(repositoryMappingMigrationRegistry) },
	}
	render := func() map[string]string {
		t.Helper()
		rendered := map[string]string{}
		for name, stage := range stages {
			sql, err := stage()
			if err != nil {
				t.Fatalf("render the %s stage: %v", name, err)
			}
			rendered[name] = sql
		}
		return rendered
	}
	configured := render()
	clear(RowSecurityClasses)
	maps.Copy(RowSecurityClasses, cloneRowSecurityClasses(repositoryItemBaseRegistry))
	for name, sql := range render() {
		if configured[name] != sql {
			t.Errorf("the item claims change the fixed %s stage", name)
		}
	}
}
