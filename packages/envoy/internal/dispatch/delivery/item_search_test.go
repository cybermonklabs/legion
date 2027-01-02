package delivery

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestANewIssueAndANewLinkSearchTheItemsByAnIndex stores issues and links on one connection while the planner reads all items,
// as it can on a table of few, and again beside many. A function that keeps its first plan then still reads all of them.
func TestANewIssueAndANewLinkSearchTheItemsByAnIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const before, items = 8, 5000
	for _, kept := range []bool{false, true} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		exec := func(statement string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		exec(`insert into projects (key, name, default_assignee) values ('FIND', 'Find', 'alice')`)
		if kept {
			exec(`alter function issues_item_claims() set plan_cache_mode = force_generic_plan`)
			exec(`alter function issue_external_links_item_claims() set plan_cache_mode = force_generic_plan`)
		}
		saves := func(number int) {
			t.Helper()
			exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('FIND-' || $1::integer, 'FIND', $1, 'Issue', '{"kind":"user","id":"alice"}', $1::text)`, number)
			exec(`insert into issue_external_links (issue_key, url, kind) values ('FIND-' || $1::integer, 'https://github.com/acme/cited/issues/' || $1::integer, 'url')`, number)
		}
		exec(`set local enable_bitmapscan = off`)
		for number := range before {
			saves(number + 1)
		}
		exec(`set local enable_bitmapscan = on`)
		exec(`insert into pull_request_items (repo, number, unfound_issue_keys, cited_addresses)
			select 'acme/found', n, array['FIND-' || n], array['acme/cited/issues/' || n] from generate_series(1, $1::integer) n`, items)
		if searched := pullRequestsReadInOrder(t, tx, func() { saves(before + 1) }); (searched == 0) != !kept {
			t.Errorf("a new issue and a new link read %d items one after another, with functions that keep their first plan: %t", searched, kept)
		}
		var marks int
		if err := tx.QueryRow(ctx, `select count(*) from pull_request_item_claim_marks where repo = 'acme/found' and number = $1`, before+1).Scan(&marks); err != nil {
			t.Fatal(err)
		}
		if marks != 2 {
			t.Errorf("the issue and the link left %d marks for the pull request that names both, want 2", marks)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func pullRequestsReadInOrder(t *testing.T, tx pgx.Tx, act func()) int {
	t.Helper()
	read := func() (rows int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `select sum(seq_tup_read)::integer from pg_stat_xact_all_tables
			where relid in ('public.pull_request_items'::regclass, 'public.pull_request_heads'::regclass, 'public.delivery_pull_requests'::regclass)`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	from := read()
	act()
	return read() - from
}

// TestASearchThatFindsNoLinkReadsNoLinkInOrder stores links in no order and settles a pull request that cites addresses which
// none of them has. A search that may stop at its first link then looks cheapest as a read of the whole table.
func TestASearchThatFindsNoLinkReadsNoLinkInOrder(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const citing, links = 990, 3000
	cited := make([]string, 12)
	for index := range cited {
		cited[index] = fmt.Sprintf("https://github.com/acme/cited/issues/%d", index+1)
	}
	if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: citing, Title: "Work", URL: firstSourceURL(citing), Author: "octocat",
		CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, AttributionInputs{CitedIssues: cited}),
	}); err != nil {
		t.Fatalf("store the pull request that cites: %v", err)
	}
	tx, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	claimMarkExec(t, tx, `set local session_replication_role = replica`)
	claimMarkExec(t, tx, `insert into issue_external_links (issue_key, url, kind)
		select $1, 'https://github.com/acme/linked/pull/' || n, 'url' from generate_series(1, $2::integer) n order by md5(n::text)`, hiddenIssue, links)
	claimMarkExec(t, tx, `analyze issue_external_links`)
	claimMarkExec(t, tx, `update pull_request_items set cited_addresses = '{}' where repo = $1 and number = $2`, gadgetsRepo, citing)
	linksRead := func() (inOrder, searches int) {
		t.Helper()
		if err := tx.QueryRow(rig.ctx, `select seq_tup_read::integer, idx_scan::integer from pg_stat_xact_user_tables
			where relid = 'public.issue_external_links'::regclass`).Scan(&inOrder, &searches); err != nil {
			t.Fatal(err)
		}
		return inOrder, searches
	}
	inOrder, searches := linksRead()
	var settled int
	if err := tx.QueryRow(rig.ctx, `select cardinality(cited_addresses) from public.settled_pull_request_item_claims($1, $2)`, gadgetsRepo, citing).Scan(&settled); err != nil || settled != len(cited) {
		t.Fatalf("the pull request holds %d cited addresses, %v; want %d", settled, err, len(cited))
	}
	inOrderAfter, searchesAfter := linksRead()
	if inOrderAfter != inOrder || searchesAfter == searches {
		t.Errorf("the claims read %d of %d links one after another and searched an index %d times, want none and at least once",
			inOrderAfter-inOrder, links, searchesAfter-searches)
	}
}

func TestAMovedIssueFindsEveryPullRequestThatNamesItsSubtreeByAnIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const rows = 5000
	naming := []struct{ table, column string }{
		{"pull_request_heads", "issue_key"},
		{"delivery_pull_requests", "issue_key"},
		{"delivery_pull_requests", "item_claim_issue_keys"},
		{"delivery_pull_requests", "attribution_title_keys"},
		{"delivery_pull_requests", "attribution_branch_keys"},
		{"delivery_pull_requests", "attribution_commit_keys"},
		{"delivery_pull_requests", "attribution_body_trailer_keys"},
		{"delivery_pull_requests", "attribution_commit_trailer_keys"},
		{"delivery_pull_requests", "attribution_title_only_keys"},
		{"pull_request_items", "own_issue_keys"},
		{"pull_request_items", "item_claim_issue_keys"},
		{"pull_request_items", "cited_addresses"},
	}
	columns := map[string]string{
		"pull_request_heads": "head_sha, head_ref, base_ref, state) select 'acme/found', n, 'head-' || n, 'work', 'main', 'open'",
		"delivery_pull_requests": `title, url, author, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys)
			select 'acme/found', n, 'Work', 'https://github.com/acme/found/pull/' || n, 'octocat', '{}', '{}', '{}', '{}'`,
		"pull_request_items": "own_claims_unread) select 'acme/found', n, false",
	}
	for _, indexed := range []bool{true, false} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		exec := func(statement string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		exec(`insert into projects (key, name, default_assignee) values ('FIND', 'Find', 'alice')`)
		exec(`insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			select 'FIND-' || n, 'FIND', n, 'Issue', '{"kind":"user","id":"alice"}', n::text, case when n = 3 then 'FIND-2' end from generate_series(1, 3) n`)
		exec(`insert into issue_external_links (issue_key, url, kind) values ('FIND-3', 'https://github.com/acme/cited/issues/3', 'url')`)
		for table, columns := range columns {
			exec(`alter table ` + table + ` disable trigger user`)
			exec(`insert into `+table+` (repo, number, `+columns+` from generate_series(1, $1::integer) n`, rows)
		}
		want := make([]int, len(naming))
		for index, named := range naming {
			want[index] = index + 1
			value := "array['FIND-3']"
			switch named.column {
			case "issue_key":
				value = "'FIND-3'"
			case "cited_addresses":
				value = "array['acme/cited/issues/3']"
			}
			exec(`update `+named.table+` set `+named.column+` = `+value+` where number = $1`, index+1)
		}
		if !indexed {
			exec(`set local enable_bitmapscan = off`)
		}
		exec(`delete from pull_request_item_claim_marks`)
		if searched := pullRequestsReadInOrder(t, tx, func() { exec(`update issues set parent_key = 'FIND-1' where key = 'FIND-2'`) }); (searched == 0) != indexed {
			t.Errorf("the move reads %d rows one after another, with its indexes in use: %t", searched, indexed)
		}
		var marked []int
		if err := tx.QueryRow(ctx, `select array_agg(distinct number order by number) from pull_request_item_claim_marks where repo = 'acme/found'`).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(marked, want) {
			t.Errorf("the move marks the pull requests %v, want %v", marked, want)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAMovedIssueReachesAPullRequestThatOnlyACommitNames moves an issue that a commit of two pull requests names, while both head
// rows stand under another issue. A search finds the one with an item by its stored claims. The one without an item gets no mark,
// and each read works its claims out.
func TestAMovedIssueReachesAPullRequestThatOnlyACommitNames(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const withItem, without = 981, 982
	claimMarkExec(t, rig.pool, `insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ('HIDE-2', 'HIDE', 2, 'The hidden parent', 'todo', '{"kind":"system","id":"test"}', 'HIDE-2', 'acme/gadgets')`)
	fake := newFakeGitHub(t)
	for _, number := range []int{withItem, without} {
		serveFirstSourcePull(t, fake, number, &firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: the work\n\nDispatch: " + hiddenIssue}})
		rig.refresh(t, fake, number)
	}
	claimMarkExec(t, rig.pool, `update pull_request_heads set issue_key = $2, attribution_source = 'title' where repo = $1`, gadgetsRepo, rig.own)
	rig.settle(t)
	claimMarkExec(t, rig.pool, `delete from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, without)
	var onlyItsCommit int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads h where h.repo = $1 and h.commit_trailer_keys = array[$2::text]
		and not exists (select from delivery_pull_requests d where d.repo = h.repo and d.number = h.number)`, gadgetsRepo, hiddenIssue).Scan(&onlyItsCommit); err != nil || onlyItsCommit != 2 {
		t.Fatalf("%d pull requests have %s in their commits alone (%v), want 2", onlyItsCommit, hiddenIssue, err)
	}
	requireHidden := func(when string) {
		t.Helper()
		for _, number := range []int{withItem, without} {
			rig.requireAdmitted(t, "an outsider "+when, rig.outsider, number, false)
			rig.requireAdmitted(t, "a reader of every project that claims it "+when, rig.both, number, true, "HIDE")
		}
	}
	requireHidden("before the moves")
	for _, move := range []struct{ name, write string }{
		{"another parent", `update issues set parent_key = 'HIDE-2' where key = $1`},
		{"another repository", `update issues set repo = 'acme/elsewhere' where key = $1`},
	} {
		claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks`)
		claimMarkExec(t, rig.pool, move.write, hiddenIssue)
		var marked []int
		if err := rig.pool.QueryRow(rig.ctx, `select coalesce(array_agg(distinct number), '{}') from pull_request_item_claim_marks where repo = $1`, gadgetsRepo).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(marked, []int{withItem}) {
			t.Errorf("%s of %s marks the pull requests %v, want %v", move.name, hiddenIssue, marked, []int{withItem})
		}
		requireHidden("after " + move.name)
		rig.settle(t)
		requireHidden("after " + move.name + " is settled")
		var same bool
		if err := rig.pool.QueryRow(rig.ctx, `select (i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread)
				is not distinct from (c.issue_keys, c.unread, c.own_claimed, c.words_unread)
			from pull_request_items i cross join lateral settled_pull_request_item_claims(i.repo, i.number) c
			where i.repo = $1 and i.number = $2`, gadgetsRepo, withItem).Scan(&same); err != nil || !same {
			t.Errorf("after %s the stored claims are those of the words: %t, %v", move.name, same, err)
		}
	}
}

// TestWordsTooLongForAnIndexEntryAreStoredAndFound stores a pull request that names a key and cites an address of random digits,
// just below and above the 2,700 bytes that an index entry holds. A link that is made later still finds it, and it is judged as
// one that names an issue nobody made.
func TestWordsTooLongForAnIndexEntryAreStoredAndFound(t *testing.T) {
	t.Parallel()
	for _, length := range []int{2600, 2800} {
		t.Run(strconv.Itoa(length), func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			random, digits := rand.New(rand.NewPCG(1, 2)), make([]byte, length)
			for index := range digits {
				digits[index] = '1' + byte(random.IntN(9))
			}
			const named, short = 703, 704
			for number, unknown := range map[int]string{named: "GDGT-" + string(digits), short: "GDGT-77"} {
				address := "https://github.com/acme/" + unknown + "/issues/5"
				head := unattributedHead(gadgetsRepo, number)
				head.Title = unknown + ": the work"
				if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, head); err != nil {
					t.Fatalf("store the head of #%d: %v", number, err)
				}
				if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
					Repo: gadgetsRepo, Number: number, Title: head.Title, URL: fmt.Sprintf("https://github.com/acme/gadgets/pull/%d", number), Author: "octocat",
					CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged,
					Attribution: ownHead(gadgetsRepo, AttributionInputs{TitleKeys: []string{unknown}, CitedIssues: []string{address}}),
				}); err != nil {
					t.Fatalf("store the delivery of #%d: %v", number, err)
				}
				var keys, addresses []string
				if err := rig.pool.QueryRow(rig.ctx, `select unfound_issue_keys, cited_addresses from pull_request_items where repo = $1 and number = $2`,
					gadgetsRepo, number).Scan(&keys, &addresses); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(keys, []string{unknown}) || !slices.Equal(addresses, []string{strings.TrimPrefix(strings.ToLower(address), "https://github.com/")}) {
					t.Errorf("#%d holds %d unknown keys and %d addresses, want the one that it names and the one that it cites", number, len(keys), len(addresses))
				}
			}
			for _, reader := range []context.Context{rig.outsider, rig.both, rig.everyone} {
				long, longProjects := rig.admits(t, reader, named)
				if known, projects := rig.admits(t, reader, short); long != known || !slices.Equal(longProjects, projects) {
					t.Errorf("the long key is admitted %t for %v, want %t for %v as a short one that no issue has", long, longProjects, known, projects)
				}
			}
			if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_items (repo, number, cited_addresses) values ($1, 705, array['acme/' || repeat('a', 20000) || '/issues/5'])`, gadgetsRepo); err != nil {
				t.Fatalf("store an item that cites a repository of one letter: %v", err)
			}
			if _, err := rig.pool.Exec(rig.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/acme/' || repeat('A', 20000) || '/issues/5', 'url')`, hiddenIssue); err != nil {
				t.Fatalf("link that address: %v", err)
			}
			var marked int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_item_claim_marks where number = 705`).Scan(&marked); err != nil || marked != 1 {
				t.Errorf("the link marked the item that cites its address %d times, %v; want once", marked, err)
			}
		})
	}
}
