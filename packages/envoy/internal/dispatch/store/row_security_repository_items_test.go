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

	// Each pull request lends to one that is stored nowhere, so that one adds no project.
	pullRequestItemRows = `
		select 'item' as place, to_jsonb(t) as held from pull_request_items t where t.number = $1::int
		union all select 'lending', to_jsonb(t) from merge_window_stack_lending t where t.lower_pr = $1::int`

	wordsNamingNothing = `attribution_title_keys = '{}', attribution_cited_issues = '{}', attribution_branch_keys = '{}', attribution_commit_keys = '{}',
		attribution_body_trailer_keys = '{}', attribution_commit_trailer_keys = '{}', attribution_title_only_keys = '{}',
		attribution_head_repo = repo, attribution_inputs_stale = false`

	unfillRepositoryKeys = ` set target_project_keys = null, target_owner_required = null, target_parties = null, source_rule_required = null, words_unread = null`

	pullRequestTargetMetadata = `array['target_project_keys', 'target_owner_required', 'target_parties',
		'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread',
		'item_claim_issue_keys', 'item_claims_unread', 'item_own_claimed', 'item_words_unread']`
)

var pullRequestItemPlaces = []string{"item", "lending"}

func openRepositories(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `
		insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
			('VISA', 'Visible', 'carol', 'carol', 'public', 'acme/default'),
			('HIDE', 'Hidden', 'carol', 'carol', 'private', 'acme/closed');
		insert into issues (key, project_key, number, title, rank, created_by, repo) values
			('VISA-1', 'VISA', 1, 'Visible', 'U', '{"kind":"user","id":"carol"}', 'acme/issue'),
			('HIDE-1', 'HIDE', 1, 'Hidden', 'U', '{"kind":"user","id":"carol"}', null)`)
	return database
}

func seedMoveIssues(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('KEYCASE-3', 'GAMMA', 3, 'gamma source control', '00000000000000000003', '{"kind":"user","id":"carol"}'),
		('KEYCASE-4', 'BETA', 4, 'beta source control', '00000000000000000004', '{"kind":"user","id":"carol"}')`)
}

func seedLending(t *testing.T, database *Store, repository string, lower, lender int) {
	t.Helper()
	changeRow(t, database, `insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
		values ($1, $2, 'NONE-1', $3, 'NONE-2', 1, 'main', now())`, repository, lower, lender)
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

func readWords(t *testing.T, database *Store, repo string, number int, issue string) {
	t.Helper()
	settleItems(t, database)
	tag, err := database.Pool.Exec(t.Context(), `update pull_request_items i set own_inputs = jsonb_build_object('version', 1, 'url', 'x',
			'head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest,
			'inputs', '{"CitedIssues":[],"BranchKeys":[],"CommitKeys":[],"BodyTrailerKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[]}'::jsonb
				|| jsonb_build_object('HeadRepo', h.repo, 'TitleKeys', array_remove(array[nullif($3::text, '')], null)))
		from pull_request_heads h where h.repo = $1 and h.number = $2 and i.repo = lower(h.repo) and i.number = h.number`, repo, number, issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the words of %s#%d in %d items: %v", repo, number, tag.RowsAffected(), err)
	}
	changeRow(t, database, `select public.refresh_pull_request_item_claims(lower($1), $2)`, repo, number)
}

func storePullRequest(t *testing.T, database *Store, repo string, number int, issue string, unread bool) {
	t.Helper()
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state) values ($1, $2, $3, 'work', 'open')`,
		repo, number, fmt.Sprintf("%040x", number))
	if !unread {
		changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author)
			values ($1::text, $2::int, 'Work', 'https://github.com/' || $1::text || '/pull/' || $2::int, 'carol')`, repo, number)
		changeRow(t, database, `update delivery_pull_requests set `+wordsNamingNothing+` where repo = $1 and number = $2`, repo, number)
		changeRow(t, database, `update delivery_pull_requests set attribution_title_keys = array_remove(array[nullif($3, '')], null) where repo = $1 and number = $2`, repo, number, issue)
		readWords(t, database, repo, number, issue)
	}
	settleItems(t, database)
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

func TestItemClaimsReachARowAboutAPullRequestAndOutliveItsHead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedMoveIssues(t, database)
	seedItemHead(t, database, 1, "first", "KEYCASE-1", "external_link")
	seedLending(t, database, "Acme/Widgets", 1, 101)
	linkItem(t, database, "KEYCASE-1", 1)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "linked before its words are read", 1, "*", "SEEDA")
	changeRow(t, database, `insert into issue_external_links (issue_key, url, kind)
		values ('KEYCASE-2', 'https://github.com/acme/widgets/pull/1/files', 'url')`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "linked by a second issue", 1, "*", "SEEDA", "SEEDB")

	inRolledBack(t, database, func(tx pgx.Tx) {
		ownerExec(t, tx, moveSecondLink)
		requireItemTargets(t, tx, "before the moved link's mark settles", 1, "*", "SEEDA", "SEEDB")
		settleItemIn(t, tx, 1)
		requireItemTargets(t, tx, "inside the move of the second link", 1, "*", "GAMMA", "SEEDA")
	})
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
	changeRow(t, database, `update merge_window_stack_lending set lower_pr = lower_pr`)
	requireItemTargets(t, database.Pool, "restamped after its head is gone", 1, "*", "SEEDA")
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "linked with no head and no words read", 1, "*", "SEEDA")
	changeRow(t, database, `delete from issue_external_links where issue_key = 'KEYCASE-1'`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "held by the issue its removed head named", 1, "SEEDA")
	changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('Acme/Widgets', 1, 'Work', 'https://github.com/acme/widgets/pull/1', 'carol', 'KEYCASE-4')`)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "attributed by a delivery record with no head", 1, "*", "BETA", "SEEDA")
	seedLending(t, database, "acme/widgets", 1, 102)
	requireItemTargets(t, database.Pool, "with a second row, stored after its head was gone", 1, "*", "BETA", "SEEDA")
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
	seedLending(t, database, "acme/widgets", 2, 102)
	requireItemTargets(t, database.Pool, "stored after the head is gone", 2, "*", "SEEDA")
}

func TestADeliveryRecordAloneHoldsARowToItsClaims(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedLending(t, database, "acme/widgets", 3, 103)
	changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('Acme/Widgets', 3, 'Work', 'https://github.com/acme/widgets/pull/3', 'carol', 'KEYCASE-1')`)
	linkItem(t, database, "KEYCASE-1", 3)
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "with the delivery row alone", 3, "*", "SEEDA")
	changeRow(t, database, `delete from delivery_pull_requests`)
	changeRow(t, database, `update merge_window_stack_lending set lower_pr = lower_pr`)
	requireItemTargets(t, database.Pool, "after the delivery row is gone", 3, "*", "SEEDA")
	settleItems(t, database)
	requireItemTargets(t, database.Pool, "after the removal settles", 3, "*", "SEEDA")
}

func TestAnUnfilledItemLeavesARowUnknownUnlessItRequiresEveryProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedItemHead(t, database, 6, "read", "KEYCASE-1", "branch")
	seedItemHead(t, database, 7, "waiting", "KEYCASE-1", "external_link")
	linkItem(t, database, "KEYCASE-1", 7)
	seedLending(t, database, "acme/widgets", 6, 106)
	seedLending(t, database, "acme/widgets", 7, 107)
	settleItems(t, database)
	empty := func(table, rows string) {
		t.Helper()
		changeRow(t, database, fmt.Sprintf(`alter table %[1]s disable trigger user; update %[1]s set target_project_keys = null where %[2]s;
			alter table %[1]s enable trigger user`, table, rows))
	}
	empty("pull_request_heads", "true")
	changeRow(t, database, `update merge_window_stack_lending set lower_pr = lower_pr`)
	requireItemTargets(t, database.Pool, "beside an unfilled head", 6, "SEEDA")
	requireItemTargets(t, database.Pool, "unread beside an unfilled head", 7, "*", "SEEDA")

	empty("pull_request_items", "number = 6")
	changeRow(t, database, `update merge_window_stack_lending set lower_pr = lower_pr`)
	requireItemTargets(t, database.Pool, "of an unfilled item", 6)
	seedLending(t, database, "acme/widgets", 6, 7)
	contentWant(t, database, `select string_agg(concat_ws(' ', lender_pr, coalesce(target_project_keys::text, 'unknown')), ', ' order by lender_pr)
		from merge_window_stack_lending where lower_pr = 6`, "7 {*,SEEDA}, 106 unknown")
}

// TestARowFollowsTheItemThatItsSpellingNames stores the same rows under three spellings of a repository, once before and once
// after two pull requests of one number. One .git comes off a spelling, so the third names the second pull request.
func TestARowFollowsTheItemThatItsSpellingNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	spellings := []struct{ repository, project string }{
		{"acme/widgets", "SEEDA"},
		{"acme/widgets.git", "SEEDA"},
		{"acme/widgets.git.git", "SEEDB"},
	}
	storeRows := func(number int) {
		t.Helper()
		for _, spelled := range spellings {
			seedLending(t, database, spelled.repository, number, 100+number)
			seedLending(t, database, spelled.repository, 200+number, number)
		}
	}
	storePullRequests := func(number int) {
		t.Helper()
		for _, stored := range []struct{ repository, issue string }{{"Acme/Widgets", "KEYCASE-1"}, {"acme/widgets.git.git", "KEYCASE-2"}} {
			changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
				values ($1, $2, 'same', 'work', 'open', $3, 'branch')`, stored.repository, number, stored.issue)
		}
		settleItems(t, database)
	}
	require := func(when string, number int) {
		t.Helper()
		held := itemTargetsOf(t, database.Pool, `
			select 'lower of ' || t.repo as place, to_jsonb(t) as held from merge_window_stack_lending t where t.lower_pr = $1::int
			union all select 'lender of ' || t.repo, to_jsonb(t) from merge_window_stack_lending t where t.lender_pr = $1::int`, number)
		for _, spelled := range spellings {
			for _, side := range []string{"lower of ", "lender of "} {
				if targets := held[side+spelled.repository]; len(targets) != 1 || !slices.Equal(targets[0], []string{spelled.project}) {
					t.Errorf("%s: a lending with the %s%s targets %#v, want %s alone", when, side, spelled.repository, targets, spelled.project)
				}
			}
		}
	}
	storeRows(51)
	storePullRequests(51)
	require("stored before the pull requests", 51)
	storePullRequests(52)
	storeRows(52)
	require("stored after the pull requests", 52)
}

// TestAChangedItemSearchesForItsRowsUnderEachSpelling plants rows of many repositories: with few, a search by the number
// alone costs the planner no more.
func TestAChangedItemSearchesForItsRowsUnderEachSpelling(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;
			insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
				select 'acme/planted-' || n % 200, n, 'NONE-1', n + 5000, 'NONE-2', 1, 'main', now() from generate_series(1, 4000) n`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `analyze merge_window_stack_lending`)
	planner := newPropagationPlanner(t, database)
	edge := targetOf(t, "merge_window_stack_lending", "pull_request_items", "lower_pr")
	unsearched := func(left string) (planned int, problems []string) {
		t.Helper()
		for _, lookup := range installedPropagationLookups(t, database) {
			if lookup.source != edge.Table || lookup.child != "merge_window_stack_lending" || lookup.upper != "" {
				continue
			}
			planned++
			statement := propagationRow.ReplaceAllString(strings.ReplaceAll(lookup.sql, left, ""), "($$1).*")
			if !lookup.update {
				statement = "select" + strings.TrimPrefix(statement, "perform")
			}
			plan := explaintest.GenericPlan(t, t.Context(), planner.session, "spelled_lookup", statement,
				[]string{"public." + lookup.source}, []string{"null"}, "set local enable_seqscan = off")
			problems = append(problems, planner.unsearched(t, plan, "t", changedRowColumn, "repo")...)
		}
		return planned, problems
	}
	if planned, problems := unsearched(""); planned == 0 || len(problems) != 0 {
		t.Errorf("%d lookups of a changed item read the lending, and these search no index for it:\n%s", planned, strings.Join(problems, "\n"))
	}
	if _, problems := unsearched(edge.Lookup + " and "); len(problems) == 0 {
		t.Error("the check passes the lookups without the spellings of the repository")
	}
}

func targetOf(t *testing.T, child, table, holds string) RowSecurityParent {
	t.Helper()
	for _, edge := range RowSecurityClasses[child].Targets {
		if edge.Table == table && strings.Contains(edge.On, holds) {
			return edge
		}
	}
	t.Fatalf("%s has no target %s that holds %q", child, table, holds)
	return RowSecurityParent{}
}

func targetOnlyRelations(classes RowSecurityList) []string {
	return slices.DeleteFunc(stampedRelations(classes), func(name string) bool { return !classes[name].TargetOnly })
}
