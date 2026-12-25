package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const prHeadsSourceIssues = 10

func writePRHeadsIssues(t *testing.T, tx pgx.Tx, multiple int) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`,
		`insert into projects (key, name, next_number, default_assignee) values ('PRH', 'Heads fixture', ` + strconv.Itoa(prHeadsSourceIssues*multiple+1) + `, 'alice')`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	rk := ""
	for n := 1; n <= prHeadsSourceIssues*multiple; n++ {
		rk = rank.Between(rk, "")
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'PRH', $2, $3, 'triage', '{"kind":"user","id":"alice"}'::jsonb, $4)`,
			"PRH-"+strconv.Itoa(n), n, "Heads issue "+strconv.Itoa(n), rk); err != nil {
			t.Fatalf("insert PRH-%d: %v", n, err)
		}
	}
}

func writePRHeadsFixture(t *testing.T, tx pgx.Tx, multiple int) {
	t.Helper()
	ctx := context.Background()
	writePRHeadsIssues(t, tx, multiple)
	for _, h := range []struct {
		repo   string
		number int
		state  string
		issue  any
	}{
		{"acme/widgets", 101, "open", "PRH-1"},
		{"acme/widgets", 102, "merged", "PRH-2"},
		{"acme/gears", 7, "closed", "PRH-2"},
		{"acme/gears", 9, "closed", "PRH-3"},
		{"acme/widgets", 140, "open", "PRH-4"},
		{"acme/gears", 12, "merged", "PRH-4"},
		{"acme/widgets", 90, "merged", nil},
	} {
		if _, err := tx.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
			values ($1::text, $2::int, md5($1::text || $2::int::text) || 'abcdef01', 'branch-' || $2::int::text, 'main', $3, $4, 'body', 'Pull ' || $2::int::text,
				'https://github.com/' || $1::text || '/pull/' || $2::int::text)`,
			h.repo, h.number, h.state, h.issue); err != nil {
			t.Fatalf("insert head %s#%d: %v", h.repo, h.number, err)
		}
	}
	if _, err := tx.Exec(ctx, `update pull_request_heads set attribution_complete = false where repo = 'acme/gears' and number = 12`); err != nil {
		t.Fatalf("mark a head's attribution incomplete: %v", err)
	}
}

type prHeadShares struct {
	issuesWithOpenOrMerged, issues int
	byState                        map[string]int
	heads                          int
}

func readPRHeadShares(t *testing.T, tx pgx.Tx) prHeadShares {
	t.Helper()
	ctx := context.Background()
	s := prHeadShares{byState: map[string]int{}}
	if err := tx.QueryRow(ctx, `
		select (select count(*) from issues where project_key = 'PRH'),
		       (select count(distinct issue_key) from pull_request_heads where state in ('open', 'merged') and issue_key is not null)`,
	).Scan(&s.issues, &s.issuesWithOpenOrMerged); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `select state, count(*) from pull_request_heads group by state`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			t.Fatal(err)
		}
		s.byState[state] = n
		s.heads += n
	}
	return s
}

func fakeCheckRuns(t *testing.T, fake *githubfake.Fake, repository, sha string) int {
	t.Helper()
	answer := httptest.NewRecorder()
	fake.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/repos/"+repository+"/commits/"+sha+"/check-runs?filter=all&per_page=1", nil))
	if answer.Code != http.StatusOK {
		t.Fatalf("the fake answered the check runs of %s at %s %d: %s", repository, sha, answer.Code, answer.Body)
	}
	var page struct {
		TotalCount *int `json:"total_count"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil || page.TotalCount == nil {
		t.Fatalf("the fake's check runs of %s at %s: %s (%v), want a total_count", repository, sha, answer.Body, err)
	}
	return *page.TotalCount
}

// The seed of heads writes, for each replica issue of the copy, the heads its clone issue holds,
// in the same states, so the copy keeps the clone's share of issues with an open or merged head and
// of open, closed and merged heads, at multiple 1 and at multiple 10. Each new head is a number past
// its repository's largest at the sha githubfake.HeadSHA gives, every other column as its source
// holds it; each head lists the check runs a fake of the same sample answers a read of them; no head
// is written twice, and a second seed writes nothing.
func TestTheHeadSeedKeepsProductionsSharesAtTheMultiple(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	for _, multiple := range []int{1, 10} {
		t.Run("multiple "+strconv.Itoa(multiple), func(t *testing.T) {
			fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets", "acme/gears"}, Latency: githubfake.LatencyNone, Sample: sample})
			if err != nil {
				t.Fatal(err)
			}
			database := storetest.Open(t)
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			writePRHeadsFixture(t, tx, multiple)

			seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
			if err != nil {
				t.Fatalf("seed: %v", err)
			}
			got := readPRHeadShares(t, tx)
			if got.issues != 10*multiple || got.issuesWithOpenOrMerged != 3*multiple {
				t.Errorf("%d of %d issues hold an open or merged head, want %d of %d", got.issuesWithOpenOrMerged, got.issues, 3*multiple, 10*multiple)
			}
			if got.heads != 7*multiple || got.byState["open"] != 2*multiple || got.byState["closed"] != 2*multiple || got.byState["merged"] != 3*multiple {
				t.Errorf("heads by state %v of %d, want open %d, closed %d, merged %d of %d", got.byState, got.heads, 2*multiple, 2*multiple, 3*multiple, 7*multiple)
			}
			wrote := 0
			for _, h := range seeded.Heads {
				if answered := fakeCheckRuns(t, fake, h.Repo, h.SHA); h.CheckRuns != answered {
					t.Errorf("head %s#%d lists %d check runs, and the fake answers %d", h.Repo, h.Number, h.CheckRuns, answered)
				}
				if !h.Seeded {
					continue
				}
				wrote++
				if h.SHA != githubfake.HeadSHA(h.Repo, h.Number) {
					t.Errorf("seeded head %s#%d is at %s, want githubfake.HeadSHA's %s", h.Repo, h.Number, h.SHA, githubfake.HeadSHA(h.Repo, h.Number))
				}
				if (h.Repo == "acme/widgets" && h.Number <= 140) || (h.Repo == "acme/gears" && h.Number <= 12) {
					t.Errorf("seeded head %s#%d is not past its repository's largest number", h.Repo, h.Number)
				}
			}
			if wrote != 7*(multiple-1) || seeded.Written != wrote || len(seeded.Heads) != 7*multiple {
				t.Errorf("the seed wrote %d heads (it says %d) of %d listed, want %d of %d", wrote, seeded.Written, len(seeded.Heads), 7*(multiple-1), 7*multiple)
			}
			var incomplete, doubled int
			if err := tx.QueryRow(ctx, `
				select (select count(*) from pull_request_heads where not attribution_complete),
				       (select count(*) from (select lower(repo), head_sha from pull_request_heads group by 1, 2 having count(*) > 1) d)`,
			).Scan(&incomplete, &doubled); err != nil {
				t.Fatal(err)
			}
			if incomplete != multiple || doubled != 0 {
				t.Errorf("%d heads carry attribution_complete false (want %d, the source's in each replica) and %d heads are written twice", incomplete, multiple, doubled)
			}

			again, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
			if err != nil {
				t.Fatalf("second seed: %v", err)
			}
			if again.Written != 0 || len(again.Heads) != 7*multiple || readPRHeadShares(t, tx).heads != 7*multiple {
				t.Errorf("a second seed wrote %d and lists %d heads, want 0 written and the same %d", again.Written, len(again.Heads), 7*multiple)
			}
		})
	}
}

// A seed holds no pull request head, since no GitHub intake ran on it, so the copy of a seed gets
// its clone heads before the replica seed: one for each clone issue, in the named repositories in
// turn, six of each ten open, three merged and one closed, at no githubfake.HeadSHA, which would
// mark the copy seeded already. Each is a head a read attributed by this build's rule, as one the
// server stored, so the delivery reconcile owes none of them, the replicas included, a read or a
// re-judge. The replica seed then holds them at the multiple, and a copy that already holds heads
// gets none. A copy with no head at all lists [] rather than null.
func TestASeedsCopyGetsItsCloneHeadsBeforeTheReplicaSeed(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	const multiple = 2
	repos := []string{"acme/widgets", "acme/gears"}
	spans := []copyProjectSpan{{Project: "PRH", Issues: prHeadsSourceIssues}}
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsIssues(t, tx, multiple)

	empty, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
	if err != nil {
		t.Fatalf("seed of a copy with no head: %v", err)
	}
	if b, err := json.Marshal(empty); err != nil || !strings.Contains(string(b), `"heads":[]`) {
		t.Errorf("a copy with no head lists %s (%v), want heads []", b, err)
	}
	if _, err := writeSeedCloneHeads(ctx, tx, spans, nil); err == nil {
		t.Error("a seed's copy with no -seed-repos got clone heads, want a refusal naming -seed-repos")
	}

	clone, err := writeSeedCloneHeads(ctx, tx, spans, repos)
	if err != nil {
		t.Fatalf("clone heads: %v", err)
	}
	if clone != prHeadsSourceIssues {
		t.Errorf("wrote %d clone heads, want one for each of the %d clone issues", clone, prHeadsSourceIssues)
	}
	rows, err := tx.Query(ctx, `select issue_key, repo, number, head_sha, state from pull_request_heads order by issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	type cloneHead struct {
		issue, repo, sha, state string
		number                  int
	}
	heads, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (cloneHead, error) {
		var h cloneHead
		return h, r.Scan(&h.issue, &h.repo, &h.number, &h.sha, &h.state)
	})
	if err != nil {
		t.Fatal(err)
	}
	byIssue := map[string]cloneHead{}
	byRepo := map[string]int{}
	byState := map[string]int{}
	for _, h := range heads {
		byIssue[h.issue] = h
		byRepo[h.repo]++
		byState[h.state]++
		if h.sha == githubfake.HeadSHA(h.repo, h.number) {
			t.Errorf("clone head %s#%d is at githubfake.HeadSHA, which marks a replica head", h.repo, h.number)
		}
	}
	if len(byIssue) != prHeadsSourceIssues || byIssue["PRH-11"] != (cloneHead{}) {
		t.Errorf("clone heads are on %d issues (PRH-11's: %+v), want one on each of PRH-1 to PRH-10 and none on a replica issue", len(byIssue), byIssue["PRH-11"])
	}
	if byRepo["acme/widgets"] != 5 || byRepo["acme/gears"] != 5 || byIssue["PRH-1"].repo != "acme/widgets" || byIssue["PRH-2"].repo != "acme/gears" {
		t.Errorf("clone heads by repository %v (PRH-1 in %s, PRH-2 in %s), want 5 each, in turn from acme/widgets", byRepo, byIssue["PRH-1"].repo, byIssue["PRH-2"].repo)
	}
	if byState["open"] != 6 || byState["merged"] != 3 || byState["closed"] != 1 || byIssue["PRH-10"].state != "closed" || byIssue["PRH-7"].state != "merged" {
		t.Errorf("clone heads by state %v (PRH-7 %s, PRH-10 %s), want 6 open, 3 merged (PRH-7 to PRH-9) and 1 closed (PRH-10)", byState, byIssue["PRH-7"].state, byIssue["PRH-10"].state)
	}

	seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
	if err != nil {
		t.Fatalf("replica seed: %v", err)
	}
	if seeded.Written != prHeadsSourceIssues || len(seeded.Heads) != prHeadsSourceIssues*multiple {
		t.Errorf("the replica seed wrote %d and lists %d heads, want %d and %d", seeded.Written, len(seeded.Heads), prHeadsSourceIssues, prHeadsSourceIssues*multiple)
	}
	if got := readPRHeadShares(t, tx); got.issuesWithOpenOrMerged != 9*multiple {
		t.Errorf("%d issues hold an open or merged head, want %d", got.issuesWithOpenOrMerged, 9*multiple)
	}
	var unread, below int64
	if err := tx.QueryRow(ctx, `select count(*) from pull_request_heads where checked_at is null`).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, deliveryHeadsBelowTheRule).Scan(&below); err != nil {
		t.Fatal(err)
	}
	if unread != 0 || below != 0 {
		t.Errorf("the delivery reconcile owes %d unread clone heads and %d below this build's attribution rule, want none: each is a head a read attributed", unread, below)
	}
	if again, err := writeSeedCloneHeads(ctx, tx, spans, repos); err != nil || again != 0 {
		t.Errorf("clone heads on a copy that holds heads: wrote %d (%v), want 0", again, err)
	}
}

// Each listed head carries its pull request's base and head refs, title, merge commit and merge
// time from its row; a replica of a merged source with a merge commit gets a merge commit of its
// own, in its row and in the list, no source's and no other head's, and keeps the source's merge
// time; and the seed lists each head's issue once, with when it closed, its explicit links and
// the checks of its Verification document, read at the copy's clock.
func TestTheHeadSeedListsEachPullAndGivesEachReplicaItsOwnMergeCommit(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	const multiple = 3
	merged := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsFixture(t, tx, multiple)
	for _, stmt := range []string{
		`update pull_request_heads set merge_commit_sha = md5(repo || number::text || 'merge') || '01234567', merged_at = '2026-11-20T10:00:00Z' where state = 'merged'`,
		`update issues set closed_at = now(), status = 'done' where key in ('PRH-2', 'PRH-14')`,
		`insert into issue_external_links (issue_key, url, kind) values ('PRH-3', 'https://github.com/acme/gears/pull/9', 'github_pr')`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	before := time.Now().Add(-time.Minute)
	seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, multiple, sample)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	stored := map[string]string{}
	rows, err := tx.Query(ctx, `select repo || '#' || number, merge_commit_sha from pull_request_heads`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, merge string
		if err := rows.Scan(&id, &merge); err != nil {
			t.Fatal(err)
		}
		stored[id] = merge
	}
	rows.Close()
	sources := map[string]bool{}
	for _, h := range seeded.Heads {
		if !h.Seeded && h.MergeCommit != "" {
			sources[h.MergeCommit] = true
		}
	}
	merges := map[string]string{}
	keys := map[string]bool{}
	for _, h := range seeded.Heads {
		id := h.Repo + "#" + strconv.Itoa(h.Number)
		if h.IssueKey != "" {
			keys[h.IssueKey] = true
		}
		if h.BaseRef != "main" || !strings.HasPrefix(h.HeadRef, "branch-") || !strings.HasPrefix(h.Title, "Pull ") {
			t.Errorf("head %s lists base %q, head %q and title %q; want its row's", id, h.BaseRef, h.HeadRef, h.Title)
		}
		if h.State != "merged" {
			if h.MergeCommit != "" || !h.MergedAt.IsZero() {
				t.Errorf("the %s head %s lists the merge commit %q at %s", h.State, id, h.MergeCommit, h.MergedAt)
			}
			continue
		}
		if h.MergeCommit == "" || h.MergeCommit != stored[id] || !h.MergedAt.Equal(merged) {
			t.Errorf("merged head %s lists the merge commit %q at %s; its row holds %q, merged at %s", id, h.MergeCommit, h.MergedAt, stored[id], merged)
		}
		if h.Seeded && (len(h.MergeCommit) != 40 || sources[h.MergeCommit]) {
			t.Errorf("replica %s lists the merge commit %q; want a full sha of its own, no source's", id, h.MergeCommit)
		}
		if other, twice := merges[h.MergeCommit]; twice {
			t.Errorf("heads %s and %s share the merge commit %s", other, id, h.MergeCommit)
		}
		merges[h.MergeCommit] = id
	}
	if len(merges) != 3*multiple {
		t.Errorf("the seed lists %d merge commits; want one for each of the %d merged heads", len(merges), 3*multiple)
	}
	if seeded.ReadAt.Before(before) || seeded.ReadAt.After(time.Now().Add(time.Minute)) || len(seeded.Issues) != len(keys) {
		t.Errorf("the seed read its facts at %s and lists %d issues; want the copy's clock now and each of the %d issues of a head once", seeded.ReadAt, len(seeded.Issues), len(keys))
	}
	for _, issue := range seeded.Issues {
		closed := issue.Key == "PRH-2" || issue.Key == "PRH-14"
		links := 0
		if issue.Key == "PRH-3" {
			links = 1
		}
		if (issue.ClosedAt != nil) != closed || issue.ExternalLinks != links || issue.VerificationChecks != 0 {
			t.Errorf("the seed lists %s as %+v; want closed %t, %d explicit links and no Verification check", issue.Key, issue, closed, links)
		}
	}
}

// Each listed head carries what the delivery reconcile reads it by, from its row: when a read of
// GitHub last stamped it and the attribution rule that read judged it by; and the other issues
// whose stored results name its head or its merge commit, which the results history's plan needs
// to leave a head out of the run. A head no read stamped lists neither time nor rule, and a head
// no other issue's result names lists no other issue.
func TestTheHeadSeedListsEachHeadsReadStampAndTheIssuesThatNameIt(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	writePRHeadsFixture(t, tx, 1)
	var artifact string
	if err := tx.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
		values ('PRH-5', 'PRH', 'verification-md', 'verification.md', 'doc', 'verification', '{"kind":"user","id":"alice"}'::jsonb)
		returning id::text`).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update pull_request_heads set merge_commit_sha = md5(repo || number::text || 'merge') || '01234567'
		where repo = 'acme/widgets' and number = 102`); err != nil {
		t.Fatal(err)
	}
	var merge string
	if err := tx.QueryRow(ctx, `select merge_commit_sha from pull_request_heads where repo = 'acme/widgets' and number = 102`).Scan(&merge); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`update pull_request_heads set checked_at = now() - interval '2 hours', attribution_rule = $1 where repo = 'acme/widgets' and number = 101`,
			[]any{delivery.AttributionRuleVersion}},
		{`update pull_request_heads set checked_at = now() - interval '3 hours', attribution_rule = $1 where repo = 'acme/widgets' and number = 102`,
			[]any{delivery.AttributionRuleVersion - 1}},
		{`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
			values ('PRH-5', 'PRH-5', $1::uuid, 'block-1', 1, 'digest', 'tester', $2, 'pass', '{"kind":"user","id":"alice"}'::jsonb)`,
			[]any{artifact, merge}},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("%s: %v", strings.Join(strings.Fields(stmt.sql), " "), err)
		}
	}
	seeded, err := seedPullRequestHeads(ctx, tx, map[string]int{"PRH": prHeadsSourceIssues}, 1, sample)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	stamped := 0
	for _, h := range seeded.Heads {
		id := h.Repo + "#" + strconv.Itoa(h.Number)
		switch {
		case h.Repo == "acme/widgets" && h.Number == 101:
			stamped++
			if h.CheckedAt == nil || h.AttributionRule != delivery.AttributionRuleVersion || len(h.NamedBy) != 0 {
				t.Errorf("%s lists checked at %v under the rule %d, named by %v; want the row's stamp at this build's rule %d and no other issue",
					id, h.CheckedAt, h.AttributionRule, h.NamedBy, delivery.AttributionRuleVersion)
			}
		case h.Repo == "acme/widgets" && h.Number == 102:
			stamped++
			if h.CheckedAt == nil || h.AttributionRule != delivery.AttributionRuleVersion-1 || !slices.Equal(h.NamedBy, []string{"PRH-5"}) {
				t.Errorf("%s lists checked at %v under the rule %d, named by %v; want the row's older rule %d and PRH-5, whose result names its merge commit %s",
					id, h.CheckedAt, h.AttributionRule, h.NamedBy, delivery.AttributionRuleVersion-1, merge)
			}
		case h.CheckedAt != nil || h.AttributionRule != 0 || len(h.NamedBy) != 0:
			t.Errorf("%s lists checked at %v under the rule %d, named by %v; want no stamp and no other issue", id, h.CheckedAt, h.AttributionRule, h.NamedBy)
		}
	}
	if stamped != 2 || merge == "" {
		t.Errorf("the seed listed %d of the two stamped heads (the merge commit of #102 is %q)", stamped, merge)
	}
}
