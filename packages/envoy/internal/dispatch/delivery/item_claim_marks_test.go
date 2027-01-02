package delivery

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type claimMarkWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

const hiddenIssueKey = "HIDE-7"

var creatingIssue = crossingWriter{"the issue", func(ctx context.Context, pool *store.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee, owner, visibility)
			values ('HIDE', 'Hidden', 'alice', 'alice', 'private') on conflict do nothing`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'HIDE', 7, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '7')`, hiddenIssueKey)
		return err
	})
}}

func claimMarkExec(t *testing.T, q claimMarkWriter, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func holdPullRequest(t *testing.T, tx pgx.Tx, repo string, number int) {
	t.Helper()
	if err := store.LockAdvisory(t.Context(), tx, store.PullRequestHeadLockOf(repo, number)); err != nil {
		t.Fatal(err)
	}
}

func claimMarkCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from pull_request_item_claim_marks`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestItemClaimMarksRetainContendedRawInsertDeleteProvenance(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	holdPullRequest(t, holder, "acme/marks", 1)
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		values ('Acme/Marks.git', 1, 'raw-head', 'raw-branch', 'main', 'open')`)
	claimMarkExec(t, database.Pool, `delete from pull_request_heads where number = 1 and repo = 'Acme/Marks.git'`)
	if count := claimMarkCount(t, database.Pool); count < 2 {
		t.Fatalf("raw insert and delete left %d marks, want both provenance records", count)
	}
	var premature int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pull_request_item_heads where repo = 'acme/marks'`).Scan(&premature); err != nil || premature != 0 {
		t.Fatalf("contended provenance rows=%d error=%v, want no mutation", premature, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var retained int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pull_request_item_heads
		where repo = 'acme/marks' and number = 1 and head_sha = 'raw-head' and head_ref = 'raw-branch'`).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("retained raw head rows=%d error=%v, want one", retained, err)
	}
	if count := claimMarkCount(t, database.Pool); count != 0 {
		t.Fatalf("settlement left %d marks", count)
	}
}

func TestAnItemIsUnreadFromTheWriteAndNotFromItsSettlement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	marked := func(write string) time.Time {
		t.Helper()
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		holdPullRequest(t, holder, "acme/marks", 1)
		claimMarkExec(t, database.Pool, write)
		var made *time.Time
		if err := database.Pool.QueryRow(ctx, `select min(created_at) from pull_request_item_claim_marks`).Scan(&made); err != nil || made == nil {
			t.Fatalf("the write left the mark %v, %v, want one that is not settled", made, err)
		}
		return *made
	}
	requireFirst := func(when string, want *time.Time) {
		t.Helper()
		if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
			t.Fatal(err)
		}
		var held *time.Time
		if err := database.Pool.QueryRow(ctx, `select first_unread_at from pull_request_items where repo = 'acme/marks' and number = 1`).Scan(&held); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if held == nil != (want == nil) || held != nil && !held.Equal(*want) {
			t.Errorf("%s, the item is first unread at %v, want %v", when, held, want)
		}
	}
	first := marked(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) values ('acme/marks', 1, 'first', 'work', 'main', 'open')`)
	requireFirst("settled after its first write", &first)
	marked(`update pull_request_heads set head_sha = 'second' where repo = 'acme/marks' and number = 1`)
	requireFirst("settled after a second write", &first)
	claimMarkExec(t, database.Pool, `update pull_request_items set item_claims_unread = false, item_words_unread = false, own_words_owed_head = null`)
	requireFirst("read whole", nil)
	third := marked(`update pull_request_heads set head_sha = 'third' where repo = 'acme/marks' and number = 1`)
	requireFirst("settled after a write that followed the read", &third)
}

func TestTheKeyFillDatesUnreadWordsFromTheStoredHead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	eventAt := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	claimMarkExec(t, database.Pool, `alter table pull_request_heads disable trigger user;
		alter table delivery_pull_requests disable trigger user`)
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at)
		values ('Acme/Marks', 1, 'stored', 'work', 'main', 'open', $1)`, eventAt)
	claimMarkExec(t, database.Pool, `insert into delivery_pull_requests (repo, number, title, url, author)
		values ('acme/marks', 2, 'Work', 'https://github.com/acme/marks/pull/2', 'carol')`)
	claimMarkExec(t, database.Pool, `alter table pull_request_heads enable trigger user;
		alter table delivery_pull_requests enable trigger user`)

	var filledAt time.Time
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		claimMarkExec(t, tx, `select fill_pull_request_item_claims('Acme/Marks', 1), fill_pull_request_item_claims('acme/marks', 2)`)
		return tx.QueryRow(ctx, `select now()`).Scan(&filledAt)
	}); err != nil {
		t.Fatal(err)
	}
	for number, want := range map[int]time.Time{1: eventAt, 2: filledAt} {
		var held *time.Time
		if err := database.Pool.QueryRow(ctx, `select first_unread_at from pull_request_items where repo = 'acme/marks' and number = $1`, number).Scan(&held); err != nil || held == nil || !held.Equal(want) {
			t.Errorf("the item of #%d is first unread at %v, %v, want %v", number, held, err, want)
		}
	}
}

// A row can name an issue that nobody has made yet. Once the row is removed, only the item knows what it named.
func TestAnIssueClaimsThePullRequestThatARemovedRowNamed(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/removed", 931
	for _, row := range []struct{ table, statement string }{
		{"pull_request_heads", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source)
			values ($1::text, $2, 'removed-head', 'legion/' || $4::text, 'main', 'open', $3::text || ': work', $4::text, 'branch')`},
		{"delivery_pull_requests", `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
				attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
				attribution_title_only_keys, attribution_head_repo)
			values ($1::text, $2, $3::text || ': work', 'https://github.com/acme/removed/pull/931', 'octocat', array[$3::text], '{}',
				array[$4::text], '{}', '{}', '{}', '{}', $1::text)`},
	} {
		for _, settled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, its removal settled before the issue %t", row.table, settled), func(t *testing.T) {
				t.Parallel()
				rig := newItemProtectionRig(t)
				requireClaims := func(when string, claims, unfound []string) {
					t.Helper()
					var gotClaims, gotUnfound []string
					if err := rig.pool.QueryRow(rig.ctx, `select item_claim_issue_keys, unfound_issue_keys from pull_request_items where repo = $1 and number = $2`,
						repo, number).Scan(&gotClaims, &gotUnfound); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(gotClaims, claims) || !slices.Equal(gotUnfound, unfound) {
						t.Errorf("%s, the item is claimed by %q and names %q, which no issue has; want %q and %q", when, gotClaims, gotUnfound, claims, unfound)
					}
				}
				claimMarkExec(t, rig.pool, row.statement, repo, number, hiddenIssueKey, rig.own)
				rig.settle(t)
				requireClaims("while the row stands", []string{rig.own}, []string{hiddenIssueKey})
				rig.requireSpelledAdmission(t, "while the row stands", repo, number, true, true)

				claimMarkExec(t, rig.pool, `delete from `+row.table+` where repo = $1 and number = $2`, repo, number)
				if settled {
					rig.settle(t)
					requireClaims("with the row removed", []string{rig.own}, []string{hiddenIssueKey})
				}
				rig.requireSpelledAdmission(t, "with the row removed", repo, number, true, true)

				if err := creatingIssue.run(rig.ctx, rig.pool); err != nil {
					t.Fatal(err)
				}
				rig.requireSpelledAdmission(t, "with the issue made", repo, number, false, true)
				rig.settle(t)
				requireClaims("with the issue's marks settled", []string{rig.own, hiddenIssueKey}, nil)
				rig.requireSpelledAdmission(t, "with the issue's marks settled", repo, number, false, true)
			})
		}
	}
}

// TestAStoredKeyCountsUntilThePullRequestWasReadWhole writes and deletes the rows of a pull request that names an issue of
// HIDE, or cites a GitHub issue that one links. A reader without HIDE is refused until the pull request was read whole. One
// that is linked and was never read is refused to a reader of HIDE too, because its words can name other projects.
func TestAStoredKeyCountsUntilThePullRequestWasReadWhole(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/removed", 932
	const head = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source,
			commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version)
		values ('acme/removed', 932, 'first', 'legion/OWN-KEY', 'main', 'open', 'Work', 'OWN-KEY', 'branch', array['HIDE-7'], '{}', 'first', 'main', RULE-VERSION)`
	const headWithoutCommits = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source)
		values ('acme/removed', 932, 'first', 'legion/OWN-KEY', 'main', 'open', 'Work', 'OWN-KEY', 'branch')`
	const uncreditedHead = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source)
		values ('acme/removed', 932, 'first', 'work', 'main', 'open', 'Work', 'none')`
	const pushed = `update pull_request_heads set head_sha = 'second' where number = 932`
	const pushedAgain = `update pull_request_heads set head_sha = 'third' where number = 932`
	const settled = `select settle_pull_request_item_claim_marks('acme/removed', 932)`
	const wordsStored = `update pull_request_items i set own_inputs = jsonb_build_object('version', RULE-VERSION, 'head_sha', h.head_sha, 'base_ref', h.base_ref,
			'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', 'x', 'inputs',
			'{"TitleKeys":[],"CitedIssues":[],"BranchKeys":["OWN-KEY"],"CommitKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[],"HeadRepo":"acme/removed","BodyTrailerKeys":[]}'::jsonb)
		from pull_request_heads h where h.number = i.number;
		select refresh_pull_request_item_claims('acme/removed', 932)`
	const read = settled + `; ` + wordsStored
	const listed = `update pull_request_heads set commit_keys_head = head_sha, commit_keys_base = base_ref, commit_keys_version = RULE-VERSION,
		commit_keys = '{}', commit_trailer_keys = '{}' where number = 932`
	const listedNaming = `update pull_request_heads set head_sha = 'named', commit_keys_head = 'named', commit_keys_base = base_ref,
		commit_keys_version = RULE-VERSION, commit_keys = array['HIDE-7'], commit_trailer_keys = '{}' where number = 932`
	const headDeleted = `delete from pull_request_heads where number = 932`
	const staleDelivery = `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
			attribution_title_only_keys, attribution_head_repo, attribution_inputs_stale)
		values ('acme/removed', 932, 'Work', 'https://github.com/acme/removed/pull/932', 'octocat', '{}', '{}', array['OWN-KEY'], '{}',
			array['HIDE-7'], '{}', '{}', 'acme/removed', true)`
	const listedDelivery = `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys)
		values ('acme/removed', 932, 'Work', 'https://github.com/acme/removed/pull/932', 'octocat', '{}', '{}', array['OWN-KEY'], array['HIDE-7'])`
	const titledDelivery = `insert into delivery_pull_requests (repo, number, title, url, author)
		values ('acme/removed', 932, 'HIDE-7: work', 'https://github.com/acme/removed/pull/932', 'octocat')`
	const cited = "https://github.com/acme/gadgets/issues/60"
	const deliveryThatCites = `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys)
		values ('acme/removed', 932, 'Work', 'https://github.com/acme/removed/pull/932', 'octocat', '{}', array['` + cited + `'], '{}', '{}')`
	const relistedDelivery = `update delivery_pull_requests set attribution_commit_keys = '{}' where number = 932`
	const deliveryDeleted = `delete from delivery_pull_requests where number = 932`

	for _, tc := range []struct {
		name   string
		writes []string
		linked bool
		hidden bool
		unread bool
		closed bool
	}{
		{name: "a commit of a head, then a push", writes: []string{head, pushed}, hidden: true},
		{name: "a commit of a head, then a push and its deletion", writes: []string{head, pushed, headDeleted}, hidden: true},
		{name: "a commit of a head, then a push whose list lacks it", writes: []string{head, pushed, listed}, hidden: true},
		{name: "a commit of a head, then a push whose list lacks it and its deletion", writes: []string{head, pushed, listed, headDeleted}, hidden: true},
		{name: "a commit of a head, then a push whose list lacks it, read whole", writes: []string{head, pushed, listed, read}},
		{name: "a commit after a whole read, then a push", writes: []string{headWithoutCommits, read, listedNaming, pushed}, hidden: true},
		{name: "a commit after a whole read, then a push and its deletion", writes: []string{headWithoutCommits, read, listedNaming, pushed, headDeleted}, hidden: true},
		{name: "a commit after a whole read, then a push whose list lacks it", writes: []string{headWithoutCommits, read, listedNaming, pushed, listed}, hidden: true},
		{name: "a commit of a head, then a push that was read whole", writes: []string{head, pushed, read}},
		{name: "a commit of a head, then a push that was read whole and its deletion", writes: []string{head, pushed, read, headDeleted}},
		{name: "a stale delivery", writes: []string{staleDelivery}, hidden: true},
		{name: "a stale delivery, then its deletion", writes: []string{staleDelivery, deliveryDeleted}, closed: true},
		{name: "a commit of a delivery, then a list that lacks it", writes: []string{listedDelivery, relistedDelivery}, hidden: true},
		{name: "a commit of a delivery beside a head, then a list that lacks it", writes: []string{headWithoutCommits, listedDelivery, relistedDelivery}, hidden: true},
		{name: "a commit of a delivery beside a head, then a list that lacks it, read whole", writes: []string{headWithoutCommits, listedDelivery, relistedDelivery, read}},
		{name: "a stale delivery beside a head", writes: []string{headWithoutCommits, staleDelivery}, hidden: true},
		{name: "a stale delivery beside a head, then its deletion", writes: []string{headWithoutCommits, staleDelivery, deliveryDeleted}, hidden: true},
		{name: "the title of an unread delivery beside a head", writes: []string{headWithoutCommits, titledDelivery}, hidden: true},
		{name: "the title of an unread delivery beside a head, then its deletion", writes: []string{headWithoutCommits, titledDelivery, deliveryDeleted}, hidden: true},
		{name: "the title of an unread delivery beside a head, then its deletion and a whole read", writes: []string{headWithoutCommits, titledDelivery, deliveryDeleted, read}},
		{name: "a stale delivery beside a head that was read whole", writes: []string{headWithoutCommits, staleDelivery, read}},
		{name: "a commit that a whole read found gone, then a second push", writes: []string{head, settled, pushed, listed, wordsStored, settled, pushedAgain}},
		{name: "a push after a whole read, then a commit of an unread delivery", writes: []string{headWithoutCommits, read, pushed, listedDelivery}, hidden: true},
		{name: "a push after a whole read, then a linked citation of an unread delivery", writes: []string{uncreditedHead, read, pushed, deliveryThatCites}, linked: true, hidden: true},
		{name: "a linked citation of an unread delivery, then a whole read", writes: []string{uncreditedHead, deliveryThatCites, read}, linked: true},
		{name: "a linked citation of a delivery beside a head, then its deletion", writes: []string{uncreditedHead, deliveryThatCites, deliveryDeleted}, linked: true, hidden: true, unread: true},
		{name: "a linked citation of a delivery beside a head, then its deletion and a whole read", writes: []string{uncreditedHead, deliveryThatCites, deliveryDeleted, read}, linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if err := pgx.BeginFunc(rig.ctx, rig.pool, func(tx pgx.Tx) error {
				for _, write := range tc.writes {
					write = strings.NewReplacer("OWN-KEY", rig.own, "RULE-VERSION", strconv.Itoa(attributiontext.Version)).Replace(write)
					if _, err := tx.Exec(rig.ctx, write); err != nil {
						return fmt.Errorf("%s: %w", write, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			rig.requireSpelledAdmission(t, "before the issue is made", repo, number, !tc.closed, !tc.closed)
			if err := creatingIssue.run(rig.ctx, rig.pool); err != nil {
				t.Fatal(err)
			}
			if tc.linked {
				rig.link(t, hiddenIssueKey, cited)
			}
			rig.requireSpelledAdmission(t, "with the issue made", repo, number, !tc.hidden && !tc.closed, !tc.unread && !tc.closed)
			rig.settle(t)
			rig.requireSpelledAdmission(t, "with the issue's marks settled", repo, number, !tc.hidden && !tc.closed, !tc.unread && !tc.closed)
		})
	}
}

func TestItemClaimMarksSkipLockedRowsWithoutPartialMutation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	issue := seedHeadIssue(t, ctx, database.Pool, 901)
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
		values ('acme/marks', 2, 'held-head', 'work', 'main', 'open', $1, 'external_link')`, issue)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	claimMarkExec(t, holder, `select from pull_request_heads where repo = 'acme/marks' and number = 2 for no key update`)
	claimMarkExec(t, database.Pool, `insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/acme/marks/pull/2', 'url')`, issue)
	if count := claimMarkCount(t, database.Pool); count == 0 {
		t.Fatal("a skipped head left no repair mark")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
}

func TestItemClaimMarksBulkDefaultRepositoryUsesNoItemLocks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	issue := seedHeadIssue(t, ctx, database.Pool, 902)
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
		values ('acme/marks', 1001, 'head', 'work', 'main', 'open', $1, 'title')`, issue)
	claimMarkExec(t, database.Pool, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		select r.repo, n, 'Work', 'https://github.com/' || r.repo || '/pull/' || n, 'octocat', case when n <= 1001 then $1 end
		from (values ('acme/marks'), ('acme/others')) r(repo), generate_series(1, 1002) n`, issue)
=======
		values ('acme/marks', 101, 'head', 'work', 'main', 'open', $1, 'title')`, issue)
	claimMarkExec(t, database.Pool, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		select r.repo, n, 'Work', 'https://github.com/' || r.repo || '/pull/' || n, 'octocat', case when n <= 101 then $1 end
		from (values ('acme/marks'), ('acme/others')) r(repo), generate_series(1, 102) n`, issue)
>>>>>>> 7d74987e09d8
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if read := pullRequestsReadInOrder(t, tx, func() {
		claimMarkExec(t, tx, `update projects set last_seq = last_seq + 1 where key = $1`, deliveryProject)
	}); read != 0 {
		t.Errorf("an event of the project read %d pull requests, want none while its default repository stays", read)
	}
	claimMarkExec(t, tx, `update projects set default_repo = 'acme/marks' where key = $1`, deliveryProject)
	var locks, marks int
	if err := tx.QueryRow(ctx, `select (select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'),
		(select count(*) from pull_request_item_claim_marks)`).Scan(&locks, &marks); err != nil {
		t.Fatal(err)
	}
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	if locks != 0 || marks != 1000 {
		t.Fatalf("bulk default repository update holds %d advisory locks and left %d marks, want 0 and 1000", locks, marks)
=======
	if locks != 0 || marks != 100 {
		t.Fatalf("bulk default repository update holds %d advisory locks and left %d marks, want 0 and 100", locks, marks)
>>>>>>> 7d74987e09d8
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	taken, err := database.DrainItemClaimMarks(ctx, "", 3)
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	if err != nil || taken != 3 || claimMarkCount(t, database.Pool) != 997 {
		t.Fatalf("first committed drain took %d error=%v, want three items and 997 remaining", taken, err)
=======
	if err != nil || taken != 3 || claimMarkCount(t, database.Pool) != 97 {
		t.Fatalf("first committed drain took %d error=%v, want three items and 97 remaining", taken, err)
>>>>>>> 7d74987e09d8
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
}

// TestAProjectsDefaultRepositoryDecidesWhoseWordsChoseAnIssue takes the repository of a project away and gives it back. While it is
// the repository of a merged pull request, the pull request's own words chose its issue, and a GitHub issue that it cites claims
// nothing. A pull request of a third repository is not looked at again.
func TestAProjectsDefaultRepositoryDecidesWhoseWordsChoseAnIssue(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const cited = "https://github.com/acme/gadgets/issues/961"
	rig.link(t, rig.away, cited)
	for number, repo := range map[int]string{960: gadgetsRepo, 962: "Acme/Gadgets.git", 963: "acme/third"} {
		claimMarkExec(t, rig.pool, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key, attribution_branch_keys, attribution_cited_issues,
				attribution_title_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
			values ($1, $2, 'Work', $3, 'octocat', $4, array[$4], array[$5], '{}', '{}', '{}', '{}', '{}', $1)`, repo, number, firstSourceURL(number), rig.own, cited)
	}
	rig.settle(t)
	requireClaims := func(when string, want ...string) {
		t.Helper()
		slices.Sort(want)
		for _, number := range []int{960, 962} {
			var claims []string
			if err := rig.pool.QueryRow(rig.ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&claims); err != nil {
				t.Fatal(err)
			}
			slices.Sort(claims)
			if !slices.Equal(claims, want) {
				t.Errorf("%s, #%d is claimed by %v, want %v", when, number, claims, want)
			}
		}
	}
	requireClaims("with the repository of the project", rig.own)
	for _, step := range []struct {
		repository string
		want       []string
	}{{"acme/another", []string{rig.own, rig.away}}, {gadgetsRepo, []string{rig.own}}} {
		claimMarkExec(t, rig.pool, `update projects set default_repo = $1 where key = 'GDGT'`, step.repository)
		var marked []string
		if err := rig.pool.QueryRow(rig.ctx, `select array_agg(repo || '#' || number order by number) from pull_request_item_claim_marks`).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if want := []string{gadgetsRepo + "#960", gadgetsRepo + "#962"}; !slices.Equal(marked, want) {
			t.Errorf("the change to %s marks %v, want %v", step.repository, marked, want)
		}
		rig.settle(t)
		requireClaims("after the change to "+step.repository, step.want...)
	}
}

func TestItemClaimMarksSettlementPreservesLateMarks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	claimMarkExec(t, database.Pool, `insert into pull_request_item_claim_marks (repo, number, head_sha) values ('acme/marks', 3, '')`)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	claimMarkExec(t, holder, `select pg_advisory_xact_lock(912734)`)
	claimMarkExec(t, database.Pool, `create function claim_mark_late_gate() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(912734); return new; end $$;
		create trigger claim_mark_late_gate before insert on pull_request_items for each row execute function claim_mark_late_gate()`)
	drained := make(chan error, 1)
	go func() {
		_, err := database.DrainItemClaimMarks(ctx, "", 1)
		drained <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	claimMarkExec(t, database.Pool, `insert into pull_request_item_claim_marks (repo, number, head_sha) values ('acme/marks', 3, 'late-head')`)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the captured mark to settle", drained); err != nil {
		t.Fatal(err)
	}
	if count := claimMarkCount(t, database.Pool); count != 1 {
		t.Fatalf("captured settlement left %d marks, want the later mark", count)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
}

func TestItemClaimMarksKeepTheEarliestOpenTransactionStart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	issue := seedHeadIssue(t, ctx, database.Pool, 903)
	begin := func() (pgx.Tx, time.Time) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		var started time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
			t.Fatal(err)
		}
		return tx, started
	}
	open := func(want int) []time.Time {
		t.Helper()
		var created []time.Time
		if err := database.Pool.QueryRow(ctx, `select array_agg(created_at order by id) from pull_request_item_claim_marks
			where repo = 'acme/marks' and number = 5`).Scan(&created); err != nil {
			t.Fatal(err)
		}
		if len(created) != want {
			t.Fatalf("the item has %d open marks, want %d", len(created), want)
		}
		return created
	}

	first, started := begin()
	claimMarkExec(t, first, `insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/acme/marks/pull/5', 'url')`, issue)
	var pastStart bool
	if err := first.QueryRow(ctx, `select statement_timestamp() > now()`).Scan(&pastStart); err != nil || !pastStart {
		t.Fatalf("the marking transaction is past its start: %t, %v; want true", pastStart, err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if created := open(1); !created[0].Equal(started) {
		t.Fatalf("the first mark was created at %s, want its transaction's start %s", created[0], started)
	}

	late, lateStarted := begin()
	claimMarkExec(t, late, `insert into pull_request_item_claim_marks (repo, number, head_sha) values ('acme/marks', 5, 'late-head')`)
	claimMarkExec(t, database.Pool, `insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/acme/marks/pull/5/files', 'url')`, issue)
	if created := open(2); !created[0].Equal(started) || !created[1].After(started) {
		t.Fatalf("marking the item again left the creation times %v, want the first at %s and the second after it", created, started)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if created := open(1); !created[0].Equal(lateStarted) {
		t.Fatalf("the mark the settling did not see was created at %s, want its transaction's start %s", created[0], lateStarted)
	}
}

func TestItemClaimMarksMarkedHeadRefreshesSynchronously(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	tx, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	holdPullRequest(t, tx, gadgetsRepo, 904)
	claimMarkExec(t, tx, store.PullRequestWritersMark, []string{gadgetsRepo}, []int64{904})
	claimMarkExec(t, tx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
		values ($1, 904, 'new-build', 'work', 'main', 'open', $2, 'title')`, gadgetsRepo, hiddenIssue)
	var keys []string
	var unread bool
	if err := tx.QueryRow(rig.ctx, `select item_claim_issue_keys, item_claims_unread from pull_request_heads where repo = $1 and number = 904`, gadgetsRepo).Scan(&keys, &unread); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{hiddenIssue}) || unread {
		t.Fatalf("same-transaction claims=%v unread=%t, want [%s] false", keys, unread, hiddenIssue)
	}
}

func TestItemClaimMarksInvalidDrainLimitWritesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	claimMarkExec(t, database.Pool, `insert into pull_request_item_claim_marks (repo, number, head_sha) values ('acme/gadgets', 1, 'head')`)
	if _, err := database.DrainItemClaimMarks(t.Context(), "", 0); err == nil {
		t.Fatal("drain accepted zero batch size")
	}
	for relation, want := range map[string]int{"pull_request_items": 0, "pull_request_item_claim_marks": 1} {
		var count int
		if err := database.Pool.QueryRow(t.Context(), fmt.Sprintf("select count(*) from %s", relation)).Scan(&count); err != nil || count != want {
			t.Fatalf("after an invalid drain %s holds %d rows, %v; want %d", relation, count, err, want)
		}
	}
}

func (r *itemProtectionRig) spelledHead(t *testing.T, repo string, number int, sha, issue string) {
	t.Helper()
	claimMarkExec(t, r.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
		values ($1, $2, $3, 'work', 'main', 'open', $4, 'branch')`, repo, number, sha, issue)
}

func (r *itemProtectionRig) requireSpelledAdmission(t *testing.T, when, repo string, number int, outsider, member bool) {
	t.Helper()
	for _, reader := range []struct {
		name string
		ctx  context.Context
		want bool
	}{{"a reader without HIDE", r.outsider, outsider}, {"a reader of HIDE", r.both, member}} {
		var role string
		var admitted bool
		if err := r.requests.QueryRow(reader.ctx, `select current_user::text, admitted from public.pull_request_item_admission($1::text, $2::integer)`,
			repo, number).Scan(&role, &admitted); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || admitted != reader.want {
			t.Errorf("%s, %s as %s is admitted to %s#%d: %t, want %t", when, reader.name, role, repo, number, admitted, reader.want)
		}
	}
}
