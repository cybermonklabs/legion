package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// comparison_reads_owed_test.go holds the owed GitHub reads of the results read
// (comparison_reads_owed): one row for each answer that reads miss, however many reads miss it,
// and the delivery reconcile's step that reads each row from GitHub once, stores the answer where
// the results read reads it, and wakes each issue that owed it (issue.github_read_landed).

// The commits the owed reads below name, each a 40-hex commit.
const (
	owedPullsCommit  = "7070707070707070707070707070707070707070"
	owedBranchCommit = "7171717171717171717171717171717171717171"
	owedHoldsCommit  = "7272727272727272727272727272727272727272"
	owedMergeCommit  = "7373737373737373737373737373737373737373"
	owedMergedHead   = "7474747474747474747474747474747474747474"
)

// owedReadsRig is one database, a stand-in GitHub (fakeGitHub) whose every request it records in
// the order sent, and the App client of that stand-in.
type owedReadsRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	fake   *fakeGitHub
	client *githubapp.Client

	mu   sync.Mutex
	sent []string
}

func newOwedReadsRig(t *testing.T) *owedReadsRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	rig := &owedReadsRig{t: t, ctx: ctx, pool: pool, fake: newFakeGitHub(t)}
	rig.client = newAppClient(t, githubtest.Spec{Record: rig.record, Handle: rig.fake.mux.ServeHTTP})
	return rig
}

func (r *owedReadsRig) record(request *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, request.Method+" "+request.URL.Path)
}

// reads is every request sent to GitHub but the installation lookups and the token mints, in the
// order sent: the reads of what a repository holds.
func (r *owedReadsRig) reads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var reads []string
	for _, sent := range r.sent {
		if strings.HasSuffix(sent, "/installation") || strings.HasSuffix(sent, "/access_tokens") {
			continue
		}
		reads = append(reads, sent)
	}
	return reads
}

// count is how many times path was sent.
func (r *owedReadsRig) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := 0
	for _, request := range r.sent {
		if request == path {
			sent++
		}
	}
	return sent
}

// reconcile is the delivery reconcile of the rig's database and stand-in GitHub.
func (r *owedReadsRig) reconcile() *Reconcile {
	return NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
}

// owe is one results read's owe of owes.
func (r *owedReadsRig) owe(owes ...OwedRead) {
	r.t.Helper()
	if err := OweComparisonReads(r.ctx, r.pool, owes); err != nil {
		r.t.Fatalf("owe %+v: %v", owes, err)
	}
}

// owedRow is one row of comparison_reads_owed as a test reads it: issues are its issue keys, and
// missing the ones among them it holds as missing.
type owedRow struct {
	kind, repo, ref, sha string
	number               int
	issues, missing      []string
	reads                int
	owedAt               time.Time
	revision             int64
}

// key is the row's key in short.
func (o owedRow) key() string {
	return fmt.Sprintf("%s %s ref=%q sha=%q number=%d", o.kind, o.repo, o.ref, o.sha, o.number)
}

// owed is every row of comparison_reads_owed, in key order, its issue keys and its missing ones
// sorted.
func (r *owedReadsRig) owed() []owedRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `
		select kind, repo, ref, sha, number, issue_keys, missing_issue_keys, reads, owed_at, revision from comparison_reads_owed
		order by kind, repo, ref, sha, number`)
	if err != nil {
		r.t.Fatalf("read comparison_reads_owed: %v", err)
	}
	defer rows.Close()
	var owed []owedRow
	for rows.Next() {
		var row owedRow
		if err := rows.Scan(&row.kind, &row.repo, &row.ref, &row.sha, &row.number, &row.issues, &row.missing, &row.reads, &row.owedAt, &row.revision); err != nil {
			r.t.Fatalf("read an owed row: %v", err)
		}
		slices.Sort(row.issues)
		slices.Sort(row.missing)
		owed = append(owed, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read comparison_reads_owed: %v", err)
	}
	return owed
}

// owedByKey is owed keyed by each row's key.
func (r *owedReadsRig) owedByKey() map[string]owedRow {
	r.t.Helper()
	byKey := map[string]owedRow{}
	for _, row := range r.owed() {
		byKey[row.key()] = row
	}
	return byKey
}

// landed is each issue.github_read_landed of issue, in order, as its payload's kind and
// repository.
func (r *owedReadsRig) landed(issue string) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from events where issue_key = $1 and type = $2 order by id`,
		issue, GitHubReadLandedEventType)
	if err != nil {
		r.t.Fatalf("read the %s events of %s: %v", GitHubReadLandedEventType, issue, err)
	}
	defer rows.Close()
	landed := []string{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			r.t.Fatalf("read an event of %s: %v", issue, err)
		}
		var read struct {
			Kind string `json:"kind"`
			Repo string `json:"repo"`
		}
		if err := json.Unmarshal(payload, &read); err != nil {
			r.t.Fatalf("decode the payload %s: %v", payload, err)
		}
		landed = append(landed, read.Kind+" "+read.Repo)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the events of %s: %v", issue, err)
	}
	return landed
}

// text is query's one text answer, or "nothing" where it answers null.
func (r *owedReadsRig) text(query string, args ...any) string {
	r.t.Helper()
	var text *string
	if err := r.pool.QueryRow(r.ctx, query, args...).Scan(&text); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	if text == nil {
		return "nothing"
	}
	return *text
}

// answerDefaultBranch makes every repository the stand-in holds answer main as its default branch.
func (r *owedReadsRig) answerDefaultBranch() {
	r.fake.handle("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(r.t, w, map[string]any{"default_branch": "main"})
	})
}

// answerCompare makes the stand-in answer each compare read of owner/repo with answer's status and
// body for the comparison (`<base>...<head>`).
func (r *owedReadsRig) answerCompare(repoFull string, answer func(comparison string) (int, string)) {
	r.fake.handle("GET /repos/"+repoFull+"/compare/{comparison}", func(w http.ResponseWriter, request *http.Request) {
		status, body := answer(request.PathValue("comparison"))
		if status == http.StatusOK {
			mustEncode(r.t, w, map[string]any{"status": body})
			return
		}
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, body)
	})
}

// compareRead is the request a compare read of base and head in acme/widgets sends.
func compareRead(base, head string) string {
	return "GET /repos/acme/widgets/compare/" + base + "..." + head
}

// One answer that many results reads miss is owed once, and read from GitHub once. Five issues
// each read their results four times, and each of the twenty reads misses one answer of each of
// the five kinds and owes them in one OweComparisonReads call, half of them under GitHub's own
// spelling of the repository: comparison_reads_owed holds one row for each answer, owed by the
// five issues, each held as missing. One reconcile pass reads each answer from GitHub once, by the
// stand-in's count of each answer's request, stores it, deletes every row, and appends one
// issue.github_read_landed of each kind to each issue. An owe adds no issue key past 1,000 to a
// row. An issue that one owe found the answer missing for and another found it stale for is held
// as missing, whether the two come in one owe or in two, and in either order.
//
// The negative control (Verification, c-once-per-answer): an owe keyed by the issue as well makes
// five rows of each answer, and the pass reads each answer from GitHub five times.
func TestOneMissOwedByManyReadsIsReadFromGitHubOnce(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	var issues []string
	for number := 1; number <= 5; number++ {
		issues = append(issues, seedHeadIssue(t, rig.ctx, rig.pool, number))
	}
	// Pull request 51 merged into main, attributed to HEAD-1 and read by this build's rule, with
	// neither the time nor the commit of its merge stored.
	stamped := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 51, HeadSHA: owedMergedHead, HeadRef: "legion/" + issues[0], BaseRef: "main",
		State: "merged", IssueKey: &issues[0], AttributionSource: "branch", AttributionComplete: true,
		Title: issues[0] + " the work", URL: "https://github.com/acme/widgets/pull/51", CheckedAt: &stamped,
	}); err != nil {
		t.Fatalf("store pull request 51 merged with no merge time or commit: %v", err)
	}

	rig.answerDefaultBranch()
	rig.answerCompare("acme/widgets", func(string) (int, string) { return http.StatusOK, "behind" })
	rig.fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"number": 7, "title": issues[1] + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/7",
			"state": "open", "merged": false, "updated_at": "2026-02-01T00:00:00Z",
			"head": map[string]any{"ref": "legion/" + issues[1], "sha": owedPullsCommit, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main"},
		}})
	})
	rig.fake.handle("GET /repos/acme/widgets/pulls/51", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 51, "title": issues[0] + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/51",
			"state": "closed", "merged": true, "merged_at": "2026-02-02T00:00:00Z", "merge_commit_sha": owedMergeCommit,
			"updated_at": "2026-02-02T00:00:00Z",
			"head":       map[string]any{"ref": "legion/" + issues[0], "sha": owedMergedHead, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base":       map[string]any{"ref": "main"},
		})
	})
	rig.fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	for read := range 20 {
		repo := "acme/widgets"
		if read%2 == 1 {
			repo = "Acme/Widgets"
		}
		issue := issues[read%len(issues)]
		rig.owe(
			OwedRead{Kind: OwedCommitPulls, Repo: repo, SHA: owedPullsCommit, IssueKey: issue},
			OwedRead{Kind: OwedDefaultBranch, Repo: repo, IssueKey: issue},
			OwedRead{Kind: OwedCommitOnBranch, Repo: repo, Ref: "main", SHA: owedBranchCommit, IssueKey: issue},
			OwedRead{Kind: OwedCommitHolds, Repo: repo, Ref: owedMergeCommit, SHA: owedHoldsCommit, IssueKey: issue},
			OwedRead{Kind: OwedMergedPullRequest, Repo: repo, Number: 51, IssueKey: issue},
		)
	}
	var keys []string
	for _, row := range rig.owed() {
		keys = append(keys, row.key())
		if !slices.Equal(row.issues, issues) || !slices.Equal(row.missing, issues) {
			t.Errorf("the owed row %s is owed by %v, %v of them missing, want each of the five issues once, each missing: %v",
				row.key(), row.issues, row.missing, issues)
		}
	}
	wantKeys := []string{
		fmt.Sprintf("commit_holds acme/widgets ref=%q sha=%q number=0", owedMergeCommit, owedHoldsCommit),
		fmt.Sprintf("commit_on_branch acme/widgets ref=\"main\" sha=%q number=0", owedBranchCommit),
		fmt.Sprintf("commit_pulls acme/widgets ref=\"\" sha=%q number=0", owedPullsCommit),
		`default_branch acme/widgets ref="" sha="" number=0`,
		`merged_pull_request acme/widgets ref="" sha="" number=51`,
	}
	if !slices.Equal(keys, wantKeys) {
		// The pass runs all the same, so a fault here also shows what it costs GitHub below.
		t.Errorf("twenty reads that miss one answer of each kind owe the rows %v, want one row for each answer: %v", keys, wantKeys)
	}

	rig.reconcile().runOnce(rig.ctx)

	for _, request := range []string{
		"GET /repos/acme/widgets/commits/" + owedPullsCommit + "/pulls",
		"GET /repos/acme/widgets",
		compareRead("main", owedBranchCommit),
		compareRead(owedHoldsCommit, owedMergeCommit),
		"GET /repos/acme/widgets/pulls/51",
	} {
		if sent := rig.count(request); sent != 1 {
			t.Errorf("one pass sent %s %d times, want once for the one answer twenty reads owed (every read: %v)", request, sent, rig.reads())
		}
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the pass left the owed rows %+v, want none", left)
	}
	for query, want := range map[string]string{
		`select string_agg(format('%s %s %s', repo, branch, readable::text), '; ') from repository_default_branches`:                                    "acme/widgets main true",
		`select string_agg(format('%s %s@%s %s', repo, branch, sha, on_branch::text), '; ') from branch_commits where sha = '` + owedBranchCommit + `'`: "acme/widgets main@" + owedBranchCommit + " true",
		`select string_agg(format('%s %s holds %s: %s', repo, commit_sha, merge_sha, holds::text), '; ') from commit_holds`:                             fmt.Sprintf("acme/widgets %s holds %s: true", owedHoldsCommit, owedMergeCommit),
		`select string_agg(format('%s#%s at %s', repo, number, head_sha), '; ') from pull_request_heads where number = 7`:                               "acme/widgets#7 at " + owedPullsCommit,
		`select string_agg(format('%s %s answered %s', repo, sha, answered::text), '; ') from commit_pull_reads`:                                        fmt.Sprintf("acme/widgets %s answered true", owedPullsCommit),
		`select string_agg(format('%s merged %s', merge_commit_sha, (merged_at is not null)::text), '; ') from pull_request_heads where number = 51`:    owedMergeCommit + " merged true",
	} {
		if got := rig.text(query); got != want {
			t.Errorf("once the reads landed, %s\n= %s\nwant %s", query, got, want)
		}
	}
	wantLanded := []string{
		"commit_holds acme/widgets", "commit_on_branch acme/widgets", "commit_pulls acme/widgets",
		"default_branch acme/widgets", "merged_pull_request acme/widgets",
	}
	for _, issue := range issues {
		landed := rig.landed(issue)
		slices.Sort(landed)
		if !slices.Equal(landed, wantLanded) {
			t.Errorf("%s holds the %s events %v, want one of each kind: %v", issue, GitHubReadLandedEventType, landed, wantLanded)
		}
	}

	// The bound, and missing over stale across owes: two owes of 700 issue keys each, 300 of the
	// second the first's, leave the row owed by the 1,000 keys it held first. The first found the
	// answer stale and the second missing, so the 300 keys both owed are held as missing, as are
	// the 300 the second added, and no key past the bound. A third owe that finds it stale for 100
	// of the keys held as missing leaves them missing.
	bounded := func(from, to int, freshness Freshness) []OwedRead {
		var owes []OwedRead
		for number := from; number < to; number++ {
			owes = append(owes, OwedRead{Kind: OwedDefaultBranch, Repo: "acme/bounded", IssueKey: fmt.Sprintf("BOUND-%d", number), Freshness: freshness})
		}
		return owes
	}
	rig.owe(bounded(0, 700, AnswerStale)...)
	rig.owe(bounded(400, 1100, AnswerMissing)...)
	rig.owe(bounded(500, 600, AnswerStale)...)
	if got := rig.text(`select format('%s keys, through BOUND-%s; %s missing, BOUND-%s through BOUND-%s',
			cardinality(issue_keys), (select max(substr(k, 7)::int) from unnest(issue_keys) k),
			cardinality(missing_issue_keys), (select min(substr(k, 7)::int) from unnest(missing_issue_keys) k),
			(select max(substr(k, 7)::int) from unnest(missing_issue_keys) k))
		from comparison_reads_owed where repo = 'acme/bounded'`); got != "1000 keys, through BOUND-999; 600 missing, BOUND-400 through BOUND-999" {
		t.Errorf("a row owed by 1,100 issues, stale for the first 700 and missing for the last 700, holds %s, "+
			"want the first 1000 keys, through BOUND-999, and 600 missing, BOUND-400 through BOUND-999", got)
	}

	// Missing over stale within one owe: a results read that owes one key for an issue twice,
	// finding the answer missing once and stale once, owes it missing, in either order.
	rig.owe(
		OwedRead{Kind: OwedDefaultBranch, Repo: "acme/folded", IssueKey: "FOLD-1", Freshness: AnswerStale},
		OwedRead{Kind: OwedDefaultBranch, Repo: "acme/folded", IssueKey: "FOLD-1", Freshness: AnswerMissing},
		OwedRead{Kind: OwedDefaultBranch, Repo: "acme/folded", IssueKey: "FOLD-2", Freshness: AnswerMissing},
		OwedRead{Kind: OwedDefaultBranch, Repo: "acme/folded", IssueKey: "FOLD-2", Freshness: AnswerStale},
		OwedRead{Kind: OwedDefaultBranch, Repo: "acme/folded", IssueKey: "FOLD-3", Freshness: AnswerStale},
	)
	folded := rig.owedByKey()[`default_branch acme/folded ref="" sha="" number=0`]
	if !slices.Equal(folded.issues, []string{"FOLD-1", "FOLD-2", "FOLD-3"}) || !slices.Equal(folded.missing, []string{"FOLD-1", "FOLD-2"}) {
		t.Errorf("one owe of FOLD-1 and FOLD-2 each found missing and stale, and of FOLD-3 found stale, holds %v, %v of them missing; "+
			"want all three, FOLD-1 and FOLD-2 missing", folded.issues, folded.missing)
	}
}

// TestAFillOfAnUnchangedHeadLeavesItsReadTime: pull request 51 is stored merged at owedMergedHead,
// read at T0, and open pull request 52 of the same issue, which holds no GitHub update time, was
// read at T1, after T0. A pass reads 51 to fill what its row lacks: either the owed read of a
// merged pull request whose merge time and commit are missing (readOwedMergedPullRequest), or the
// head refresh of a row a rule older than this build's judged (ListStalePullRequestHeads), with
// its merge stored. Either way it stamps this build's rule, and where GitHub names the head and
// state the row holds that is no newer reading of the head, so 51 keeps T0. The controls are
// GitHub naming another head of 51: the read teaches a head and stamps 51 read now. In every row
// the heads list 52 first: 51 orders by GitHub's update time, which no read moves, and 52 by its
// read at T1 (headsAttributedQuery).
func TestAFillOfAnUnchangedHeadLeavesItsReadTime(t *testing.T) {
	t.Parallel()
	const movedHead = "7575757575757575757575757575757575757575"
	readAt := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	openReadAt := readAt.Add(time.Hour)
	mergedAt := time.Date(2026, time.February, 2, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		// owed is the owed read of 51's missing merge; without it, 51 holds its merge and an
		// older rule's stamp, and the head refresh re-judges it.
		owed      bool
		head      string
		restamped bool
	}{
		{"an owed merge fill where GitHub names the head and state the row holds", true, owedMergedHead, false},
		{"control: an owed merge fill where GitHub names another head", true, movedHead, true},
		{"a re-judgement under this build's rule where GitHub names the head and state the row holds", false, owedMergedHead, false},
		{"control: a re-judgement where GitHub names another head", false, movedHead, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwedReadsRig(t)
			issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
			stored := PullRequestHead{
				Repo: "acme/widgets", Number: 51, HeadSHA: owedMergedHead, HeadRef: "legion/" + issue, BaseRef: "main",
				State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
				Title: issue + " the work", URL: "https://github.com/acme/widgets/pull/51", CheckedAt: &readAt,
			}
			if !row.owed {
				stored.MergeCommitSHA, stored.MergedAt = owedMergeCommit, &mergedAt
			}
			if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, stored); err != nil {
				t.Fatalf("store pull request 51 merged: %v", err)
			}
			if !row.owed {
				stampLegacyAttributionRule(t, rig.ctx, rig.pool, "acme/widgets", 51)
			}
			if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
				Repo: "acme/widgets", Number: 52, HeadSHA: owedPullsCommit, HeadRef: "legion/" + issue, BaseRef: "main",
				State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
				Title: issue + " more work", URL: "https://github.com/acme/widgets/pull/52", CheckedAt: &openReadAt,
			}); err != nil {
				t.Fatalf("store pull request 52 open: %v", err)
			}
			rig.fake.handle("GET /repos/acme/widgets/pulls/51", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{
					"number": 51, "title": issue + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/51",
					"state": "closed", "merged": true, "merged_at": mergedAt.Format(time.RFC3339), "merge_commit_sha": owedMergeCommit,
					"updated_at": mergedAt.Format(time.RFC3339),
					"head":       map[string]any{"ref": "legion/" + issue, "sha": row.head, "repo": map[string]any{"full_name": "acme/widgets"}},
					"base":       map[string]any{"ref": "main"},
				})
			})
			rig.fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{})
			})
			if row.owed {
				rig.owe(OwedRead{Kind: OwedMergedPullRequest, Repo: "acme/widgets", Number: 51, IssueKey: issue})
			}

			rig.reconcile().runOnce(rig.ctx)

			if sent := rig.count("GET /repos/acme/widgets/pulls/51"); sent != 1 {
				t.Fatalf("the pass read pull request 51 %d times, want once", sent)
			}
			merged, found, err := MergedPullRequestOf(rig.ctx, rig.pool, "acme/widgets", 51)
			if err != nil || !found || merged.MergedAt == nil || merged.MergeCommitSHA != owedMergeCommit ||
				merged.AttributionRule != AttributionRuleVersion {
				t.Fatalf("pull request 51 after the read = %+v, %t, %v; want its merge time, its merge commit and this build's rule", merged, found, err)
			}
			after := readHead(t, rig.ctx, rig.pool, "acme/widgets", 51)
			if restamped := after.CheckedAt == nil || !after.CheckedAt.Equal(readAt); restamped != row.restamped {
				t.Errorf("pull request 51's read time after the read is %v, want it moved %t (it was %s)", after.CheckedAt, row.restamped, readAt)
			}
			heads, err := NewAttributor().HeadsAttributedTo(rig.ctx, rig.pool, issue)
			if err != nil {
				t.Fatalf("read the heads of %s: %v", issue, err)
			}
			var order []int
			for _, head := range heads {
				order = append(order, head.Number)
			}
			want := []int{52, 51}
			if !slices.Equal(order, want) {
				t.Errorf("the heads of %s list %v after the read, want %v", issue, order, want)
			}

			// The row holds this build's rule and a read time, so no later pass offers it again:
			// a kept read time makes nothing due.
			rig.reconcile().runOnce(rig.ctx)
			if sent := rig.count("GET /repos/acme/widgets/pulls/51"); sent != 1 {
				t.Errorf("a second pass read pull request 51 again: %d reads in all, want the first pass's one", sent)
			}
		})
	}
}

// An owe past the bound drops no issue key in silence: it logs each one it leaves out, with the
// row's key. One owe of 1,001 issues leaves the last of them out of the row it writes (the fold),
// and a later owe of that full row leaves out the issue it adds (the statement), while an issue
// the row holds already takes no line.
func TestAnOwePastTheBoundLogsEachIssueKeyItLeavesOut(t *testing.T) {
	// Not parallel: it installs the process-wide default logger with logtest.SetDefault and reads that log.
	rig := newOwedReadsRig(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	owe := func(issue string) OwedRead {
		return OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: owedBranchCommit, IssueKey: issue}
	}
	owes := make([]OwedRead, 0, owedReadIssueKeys+1)
	for number := range owedReadIssueKeys + 1 {
		owes = append(owes, owe(fmt.Sprintf("BOUND-%d", number)))
	}

	rig.owe(owes...)
	rig.owe(owe("BOUND-0"), owe("LATE-1"))

	var leftOut []string
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "dispatch: an owed comparison read holds its most issue keys and leaves an issue out" {
			leftOut = append(leftOut, fmt.Sprintf("%v %v ref=%v sha=%v number=%v: %v",
				line["kind"], line["repo"], line["ref"], line["sha"], line["number"], line["issue"]))
		}
	}
	row := fmt.Sprintf("commit_on_branch acme/widgets ref=main sha=%s number=0", owedBranchCommit)
	if want := []string{row + ": BOUND-1000", row + ": LATE-1"}; !slices.Equal(leftOut, want) {
		t.Errorf("the owes past the bound logged the issue keys left out as %v, want each one once: %v\n%s", leftOut, want, logs.String())
	}
	owed := rig.owed()
	if len(owed) != 1 {
		t.Fatalf("after the owes past the bound comparison_reads_owed holds %d rows, want one row owed by BOUND-0 through BOUND-999: %+v",
			len(owed), owed)
	}
	if issues := owed[0].issues; len(issues) != owedReadIssueKeys || slices.Contains(issues, "BOUND-1000") || slices.Contains(issues, "LATE-1") {
		t.Errorf("after the owes past the bound comparison_reads_owed's one row is owed by %d issues, want BOUND-0 through BOUND-999; "+
			"it holds BOUND-1000: %t, LATE-1: %t", len(issues), slices.Contains(issues, "BOUND-1000"), slices.Contains(issues, "LATE-1"))
	}
}

// One pass reads at most 100 owed rows: the default branch rows first, then the rows read the
// fewest times, then the rows owed longest. The pass's line says how many it read and how many it
// left owed. 103 rows are owed: three default branch rows read seven times, and 100 rows of a
// commit's place on a branch, each read 0, 1 or 2 times and owed at a moment of its own.
func TestTheDrainReadsAtMostOneHundredOwedReadsAPass(t *testing.T) {
	// Not parallel: it installs the process-wide default logger with logtest.SetDefault and reads that log.
	rig := newOwedReadsRig(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	rig.answerDefaultBranch()
	rig.answerCompare("acme/widgets", func(string) (int, string) { return http.StatusOK, "diverged" })

	type owedAt struct {
		sha   string
		reads int
		at    time.Time
	}
	base := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	var owes []OwedRead
	var branchRows []owedAt
	for index := range 100 {
		sha := fmt.Sprintf("%040x", index+1)
		owes = append(owes, OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: sha})
		branchRows = append(branchRows, owedAt{
			sha: sha, reads: index % 3, at: base.Add(time.Duration((index*37)%100) * time.Minute),
		})
	}
	for index := range 3 {
		owes = append(owes, OwedRead{Kind: OwedDefaultBranch, Repo: fmt.Sprintf("acme/repo-%d", index)})
	}
	rig.owe(owes...)
	for _, row := range branchRows {
		if _, err := rig.pool.Exec(rig.ctx, `update comparison_reads_owed set reads = $2, owed_at = $3
			where kind = 'commit_on_branch' and sha = $1`, row.sha, row.reads, row.at); err != nil {
			t.Fatalf("set the reads and the owe of %s: %v", row.sha, err)
		}
	}
	// The default branch rows are read the most times and owed the latest, and still come first.
	for index := range 3 {
		if _, err := rig.pool.Exec(rig.ctx, `update comparison_reads_owed set reads = 7, owed_at = $2
			where kind = 'default_branch' and repo = $1`, fmt.Sprintf("acme/repo-%d", index), base.Add(48*time.Hour+time.Duration(index)*time.Minute)); err != nil {
			t.Fatalf("set the reads and the owe of acme/repo-%d: %v", index, err)
		}
	}
	slices.SortStableFunc(branchRows, func(a, b owedAt) int {
		return cmp.Or(cmp.Compare(a.reads, b.reads), a.at.Compare(b.at))
	})
	want := []string{"GET /repos/acme/repo-0", "GET /repos/acme/repo-1", "GET /repos/acme/repo-2"}
	for _, row := range branchRows[:97] {
		want = append(want, compareRead("main", row.sha))
	}

	rig.reconcile().runOnce(rig.ctx)

	if got := rig.reads(); !slices.Equal(got, want) {
		t.Errorf("one pass read\n%v\nwant the 100 owed rows in order, the default branches first, then the fewest reads, then the oldest owe:\n%v", got, want)
	}
	var left []string
	for _, row := range rig.owed() {
		left = append(left, compareRead(row.ref, row.sha))
	}
	wantLeft := []string{}
	for _, row := range branchRows[97:] {
		wantLeft = append(wantLeft, compareRead("main", row.sha))
	}
	slices.Sort(left)
	slices.Sort(wantLeft)
	if !slices.Equal(left, wantLeft) {
		t.Errorf("the pass left %v owed, want the three rows past the bound: %v", left, wantLeft)
	}
	line, logged := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
		return line["msg"] == "dispatch delivery: owed comparison reads"
	})
	if !logged {
		t.Fatalf("the pass logged no line of its owed reads:\n%s", logs.String())
	}
	if line["read"] != float64(100) || line["landed"] != float64(100) || line["failed"] != float64(0) || line["left"] != float64(3) {
		t.Errorf("the pass's line of its owed reads = %v, want read 100, landed 100, failed 0 and left 3", line)
	}
}

// A read that fails stays owed, one read more, and a refusal is stored where the results read
// reads it. A 5xx keeps its row with reads 1 and stores nothing. A rate limit ends the step and is
// its error: the row it met keeps one read more, and the rows after it are neither read nor
// touched. A repository the App cannot read (its installation lookup answers 404) stores its
// default branch unreadable, keeping the branch name stored before it, and a refused compare read
// of a branch, which a 403 is too, is stored as that branch's refusal, but for the repository's
// stored default branch. Every other kind of a refused read is deleted, with nothing stored.
// GitHub's 422 `No commit found` for a compared pair is a refusal too, and no failure of the pass:
// a compare read of a branch stores the branch's refusal, but for the stored default branch, a
// read of a hold stores nothing, every such row leaves the queue, and the pass's attempt at reading
// GitHub is recorded succeeded.
func TestAReadThatFailsStaysOwedAndARefusalIsStored(t *testing.T) {
	t.Parallel()
	t.Run("a 5xx", func(t *testing.T) {
		t.Parallel()
		rig := newOwedReadsRig(t)
		rig.answerCompare("acme/widgets", func(string) (int, string) { return http.StatusBadGateway, "Server Error" })
		issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
		rig.owe(OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: owedBranchCommit, IssueKey: issue})

		if err := rig.reconcile().readOwedComparisonReads(rig.ctx, time.Now()); err != nil {
			t.Fatalf("the step met a 5xx and failed with %v, want no error of the step", err)
		}

		owed := rig.owed()
		if len(owed) != 1 || owed[0].reads != 1 || !slices.Equal(owed[0].issues, []string{issue}) {
			t.Errorf("after a 5xx comparison_reads_owed holds %+v, want the one row, owed by %s, read once", owed, issue)
		}
		if got := rig.text(`select count(*)::text from branch_commits`); got != "0" {
			t.Errorf("a 5xx stored %s branch answers, want none", got)
		}
		if landed := rig.landed(issue); len(landed) != 0 {
			t.Errorf("a 5xx woke %s with %v, want nothing", issue, landed)
		}
	})

	t.Run("a rate limit", func(t *testing.T) {
		t.Parallel()
		rig := newOwedReadsRig(t)
		issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
		rig.answerDefaultBranch()
		const limited = "7575757575757575757575757575757575757575"
		rig.fake.handle("GET /repos/acme/widgets/compare/{comparison}", func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("comparison") != "main..."+limited {
				mustEncode(t, w, map[string]any{"status": "behind"})
				return
			}
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		})
		later := []string{"7676767676767676767676767676767676767676", "7777777777777777777777777777777777777777"}
		rig.owe(
			OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets"},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: limited, IssueKey: issue},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: later[0]},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: later[1]},
		)
		base := time.Now().Add(-time.Hour)
		for index, sha := range []string{limited, later[0], later[1]} {
			if _, err := rig.pool.Exec(rig.ctx, `update comparison_reads_owed set owed_at = $2 where sha = $1`,
				sha, base.Add(time.Duration(index)*time.Minute)); err != nil {
				t.Fatalf("set the owe of %s: %v", sha, err)
			}
		}
		before := rig.owedByKey()

		err := rig.reconcile().readOwedComparisonReads(rig.ctx, time.Now())

		if _, limitedErr := githubapp.AsRateLimit(err); !limitedErr {
			t.Fatalf("the step met a rate limit and answered %v, want the rate limit as its error", err)
		}
		if got, want := rig.reads(), []string{"GET /repos/acme/widgets", compareRead("main", limited)}; !slices.Equal(got, want) {
			t.Errorf("the step read %v, want the default branch and the limited read, and nothing after the limit: %v", got, want)
		}
		after := rig.owedByKey()
		for key, row := range before {
			left, owed := after[key]
			switch {
			case row.kind == "default_branch":
				if owed {
					t.Errorf("the default branch read before the limit is still owed: %+v", left)
				}
			case row.sha == limited:
				if !owed || left.reads != 1 || left.revision != row.revision {
					t.Errorf("the limited read is owed as %+v (owed %v), want it kept with one read more and its revision", left, owed)
				}
			default:
				if !owed || left.reads != 0 || left.revision != row.revision || !left.owedAt.Equal(row.owedAt) {
					t.Errorf("a read after the limit is owed as %+v (owed %v), want it untouched: %+v", left, owed, row)
				}
			}
		}
		if got := rig.landed(issue); len(got) != 0 {
			t.Errorf("the rate-limited read woke %s with %v, want none", issue, got)
		}
	})

	t.Run("a refusal", func(t *testing.T) {
		t.Parallel()
		rig := newOwedReadsRig(t)
		issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
		rig.fake.answerInstallation("acme/gone", http.StatusNotFound)
		rig.fake.answerInstallation("acme/lost", http.StatusNotFound)
		rig.answerCompare("acme/widgets", func(string) (int, string) {
			return http.StatusForbidden, "Resource not accessible by integration"
		})
		if _, err := rig.pool.Exec(rig.ctx, `insert into repository_default_branches (repo, branch, readable, read_at)
			values ('acme/lost', 'trunk', true, now() - interval '1 hour')`); err != nil {
			t.Fatalf("store acme/lost's default branch: %v", err)
		}
		owes := []OwedRead{
			{Kind: OwedDefaultBranch, Repo: "acme/gone"},
			// acme/lost's default branch, read an hour ago, is past its span: the read found it stale.
			{Kind: OwedDefaultBranch, Repo: "acme/lost", Freshness: AnswerStale},
			{Kind: OwedCommitOnBranch, Repo: "acme/gone", Ref: "release", SHA: owedBranchCommit},
			{Kind: OwedCommitOnBranch, Repo: "acme/lost", Ref: "trunk", SHA: owedBranchCommit},
			{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "deleted", SHA: owedBranchCommit},
			{Kind: OwedCommitPulls, Repo: "acme/gone", SHA: owedPullsCommit},
			{Kind: OwedCommitHolds, Repo: "acme/gone", Ref: owedMergeCommit, SHA: owedHoldsCommit},
			{Kind: OwedMergedPullRequest, Repo: "acme/gone", Number: 9},
		}
		for index := range owes {
			owes[index].IssueKey = issue
		}
		rig.owe(owes...)

		if err := rig.reconcile().readOwedComparisonReads(rig.ctx, time.Now()); err != nil {
			t.Fatalf("the step met refusals and failed with %v, want no error of the step", err)
		}

		if left := rig.owed(); len(left) != 0 {
			t.Errorf("the refused reads left %+v owed, want none", left)
		}
		for query, want := range map[string]string{
			`select string_agg(format('%s %s readable %s', repo, coalesce(nullif(branch, ''), 'none'), readable::text), '; ' order by repo) from repository_default_branches`: "acme/gone none readable false; acme/lost trunk readable false",
			`select string_agg(format('%s %s', repo, branch), '; ' order by repo) from branch_compare_refusals`:                                                               "acme/gone release; acme/widgets deleted",
			`select count(*)::text from branch_commits`:    "0",
			`select count(*)::text from commit_pull_reads`: "0",
			`select count(*)::text from commit_holds`:      "0",
		} {
			if got := rig.text(query); got != want {
				t.Errorf("after the refusals %s\n= %s\nwant %s", query, got, want)
			}
		}
		got := rig.landed(issue)
		slices.Sort(got)
		want := []string{
			"commit_on_branch acme/gone", "commit_on_branch acme/widgets",
			"default_branch acme/gone", "default_branch acme/lost",
		}
		if !slices.Equal(got, want) {
			t.Errorf("the completed refusals woke %s with %v, want %v", issue, got, want)
		}
	})

	t.Run("a 422 for the pair", func(t *testing.T) {
		t.Parallel()
		rig := newOwedReadsRig(t)
		issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
		rig.answerCompare("acme/widgets", func(comparison string) (int, string) {
			_, head, _ := strings.Cut(comparison, "...")
			return http.StatusUnprocessableEntity, "No commit found for SHA: " + head
		})
		if _, err := rig.pool.Exec(rig.ctx, `insert into repository_default_branches (repo, branch, readable, read_at)
			values ('acme/widgets', 'main', true, now())`); err != nil {
			t.Fatalf("store acme/widgets's default branch: %v", err)
		}
		rig.owe(
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "release", SHA: owedBranchCommit, IssueKey: issue},
			// main is acme/widgets's stored default branch, which no refusal holds.
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: owedBranchCommit, IssueKey: issue},
			OwedRead{Kind: OwedCommitHolds, Repo: "acme/widgets", Ref: owedMergeCommit, SHA: owedHoldsCommit, IssueKey: issue},
		)
		pass, reads := leasedReconciles(t, rig.ctx, rig.pool, rig.reconcile())

		pass()

		for _, request := range []string{
			compareRead("release", owedBranchCommit), compareRead("main", owedBranchCommit), compareRead(owedHoldsCommit, owedMergeCommit),
		} {
			if sent := rig.count(request); sent != 1 {
				t.Errorf("the pass sent %s %d times, want once (every read: %v)", request, sent, rig.reads())
			}
		}
		if left := rig.owed(); len(left) != 0 {
			t.Errorf("the pairs GitHub answered 422 for left %+v owed, want none", left)
		}
		for query, want := range map[string]string{
			`select string_agg(format('%s %s', repo, branch), '; ' order by repo, branch) from branch_compare_refusals`: "acme/widgets release",
			`select count(*)::text from branch_commits`:                                                                 "0",
			`select count(*)::text from commit_holds`:                                                                   "0",
		} {
			if got := rig.text(query); got != want {
				t.Errorf("after the 422s %s\n= %s\nwant %s", query, got, want)
			}
		}
		if got, want := rig.landed(issue), []string{"commit_on_branch acme/widgets"}; !slices.Equal(got, want) {
			t.Errorf("the 422s woke %s with %v, want the one stored refusal's wake: %v", issue, got, want)
		}
		if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded {
			t.Errorf("the pass recorded %+v, want one succeeded %s attempt: GitHub's 422 for a pair is an answer", got, githubreads.DeliveryReconcile)
		}
	})
}

// A re-owe during the read retains a newer revision and both issue keys. The first pass's
// settlement reads the issues the row holds by then, both held as missing, so its answer wakes
// both, and the row it keeps holds each of them as stale. The second pass finds the answer stored
// fresh, asks GitHub nothing (answeredAlready), deletes the row and sends no wake for an equal
// answer.
func TestAnOweMadeDuringTheReadStaysForTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	first, second := seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)
	var once sync.Once
	rig.fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() {
			if err := OweComparisonReads(context.WithoutCancel(r.Context()), rig.pool, []OwedRead{
				{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: second, Freshness: AnswerMissing},
			}); err != nil {
				t.Errorf("owe the read while GitHub answers it: %v", err)
			}
		})
		mustEncode(t, w, map[string]any{"default_branch": "main"})
	})
	rig.owe(OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: first, Freshness: AnswerMissing})
	before := rig.owed()
	if len(before) != 1 || !slices.Equal(before[0].missing, []string{first}) {
		t.Fatalf("before the pass comparison_reads_owed holds %+v, want one row holding %s as missing", before, first)
	}

	rig.reconcile().runOnce(rig.ctx)

	after := rig.owed()
	if len(after) != 1 || after[0].revision <= before[0].revision ||
		!slices.Equal(after[0].issues, []string{first, second}) || after[0].reads != 0 {
		t.Fatalf("the row owed while the drain read it is %+v (before the pass %+v), want it kept with a newer revision, owed by %s and %s, and no read more",
			after, before, first, second)
	}
	if len(after[0].missing) != 0 {
		t.Errorf("the kept row holds %v as missing, want the two issues the pass woke held as stale", after[0].missing)
	}
	if got := rig.text(`select format('%s %s', branch, readable::text) from repository_default_branches where repo = 'acme/widgets'`); got != "main true" {
		t.Errorf("the answer read while the owe landed is stored as %s, want main true", got)
	}
	for _, issue := range []string{first, second} {
		if got := rig.landed(issue); !slices.Equal(got, []string{"default_branch acme/widgets"}) {
			t.Errorf("%s, which owed the read when the first pass settled it, was woken with %v, want one default_branch wake", issue, got)
		}
	}

	rig.reconcile().runOnce(rig.ctx)

	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the next pass left %+v owed, want none", left)
	}
	if sent := rig.count("GET /repos/acme/widgets"); sent != 1 {
		t.Errorf("the two passes read the default branch %d times, want once: the second finds it stored fresh", sent)
	}
	for _, issue := range []string{first, second} {
		if got := rig.landed(issue); len(got) != 1 {
			t.Errorf("the equal second answer woke %s again: %v", issue, got)
		}
	}
}

// An owe that lands after the answer it owes was stored still wakes its issue. HEAD-2's results
// read finds acme/widgets's default branch missing, as HEAD-1's did, but its owe lands only once
// the pass that read the branch for HEAD-1 has stored it, woken HEAD-1 and deleted HEAD-1's row:
// it is a new row, holding HEAD-2 as missing. The next pass finds the branch stored fresh, asks
// GitHub nothing, and wakes HEAD-2 once, since HEAD-2's read answered it unknown.
// HEAD-1 is woken no more.
func TestAnOweThatLandsAfterTheAnswerIsStoredStillWakesItsIssue(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	first, late := seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)
	rig.answerDefaultBranch()
	found := func() Freshness {
		t.Helper()
		stored, err := ReadStoredDefaultBranch(rig.ctx, rig.pool, "acme/widgets", time.Now())
		if err != nil {
			t.Fatalf("read the stored default branch of acme/widgets: %v", err)
		}
		return stored.Freshness
	}
	rig.owe(OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: first, Freshness: found()})
	lateFound := found()
	if lateFound != AnswerMissing {
		t.Fatalf("before the first pass, the late read finds the default branch %v, want missing", lateFound)
	}

	rig.reconcile().runOnce(rig.ctx)

	if left := rig.owed(); len(left) != 0 {
		t.Fatalf("the first pass left %+v owed, want none", left)
	}
	if got := rig.landed(first); !slices.Equal(got, []string{"default_branch acme/widgets"}) {
		t.Fatalf("the first pass woke %s with %v, want one default_branch wake", first, got)
	}
	if got := rig.landed(late); len(got) != 0 {
		t.Fatalf("the first pass woke %s, which owed nothing yet, with %v", late, got)
	}

	rig.owe(OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: late, Freshness: lateFound})
	if owed := rig.owed(); len(owed) != 1 || !slices.Equal(owed[0].issues, []string{late}) || !slices.Equal(owed[0].missing, []string{late}) {
		t.Fatalf("the late owe left %+v owed, want one new row holding %s as missing", owed, late)
	}

	rig.reconcile().runOnce(rig.ctx)

	if sent := rig.count("GET /repos/acme/widgets"); sent != 1 {
		t.Errorf("the two passes read the default branch %d times, want once: the second finds it stored fresh", sent)
	}
	if got := rig.text(`select format('%s %s', branch, readable::text) from repository_default_branches where repo = 'acme/widgets'`); got != "main true" {
		t.Errorf("the second pass stored the default branch as %s, want the same main true", got)
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the second pass left %+v owed, want none", left)
	}
	for _, issue := range []string{first, late} {
		if got := rig.landed(issue); !slices.Equal(got, []string{"default_branch acme/widgets"}) {
			t.Errorf("after both passes %s was woken with %v, want one default_branch wake: the late owe's equal answer wakes %s once, and %s no more",
				issue, got, late, first)
		}
	}
}

// An equal answer to an owe of a stale answer wakes nobody: the issue's read answered the stored
// answer as it stands. acme/widgets's default branch, main, a no of main for a commit, and a
// refusal of a compare read of release were each stored an hour ago, past BranchCommitStaleAfter.
// Two issues read each of them stale and owe its read again. One pass reads each from GitHub, which
// answers each as it is stored; the pass stores each again, fresh, deletes each row and wakes
// neither issue.
func TestAnEqualAnswerToAStaleOweWakesNobody(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issues := []string{seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)}
	rig.answerDefaultBranch()
	rig.answerCompare("acme/widgets", func(comparison string) (int, string) {
		if strings.HasPrefix(comparison, "release...") {
			return http.StatusForbidden, "Resource not accessible by integration"
		}
		return http.StatusOK, "diverged"
	})
	for _, statement := range []string{
		`insert into repository_default_branches (repo, branch, readable, read_at) values ('acme/widgets', 'main', true, now() - interval '1 hour')`,
		`insert into branch_commits (repo, branch, sha, on_branch, checked_at) values ('acme/widgets', 'main', '` + owedBranchCommit + `', false, now() - interval '1 hour')`,
		`insert into branch_compare_refusals (repo, branch, refused_at) values ('acme/widgets', 'release', now() - interval '1 hour')`,
	} {
		if _, err := rig.pool.Exec(rig.ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	now := time.Now()
	defaultBranch, err := ReadStoredDefaultBranch(rig.ctx, rig.pool, "acme/widgets", now)
	if err != nil || defaultBranch.Branch != "main" || defaultBranch.Freshness != AnswerStale {
		t.Fatalf("the stored default branch is %+v, %v; want main, stale", defaultBranch, err)
	}
	onMain, onMainFound, err := ReadStoredCommitOnBranch(rig.ctx, rig.pool, "acme/widgets", "main", owedBranchCommit, now)
	if err != nil || onMain != BranchDoesNotCarry || onMainFound != AnswerStale {
		t.Fatalf("main stands for the commit as %v (%v), %v; want does not carry, stale", onMain, onMainFound, err)
	}
	onRelease, onReleaseFound, err := ReadStoredCommitOnBranch(rig.ctx, rig.pool, "acme/widgets", "release", owedBranchCommit, now)
	if err != nil || onRelease != BranchUnseen || onReleaseFound != AnswerStale {
		t.Fatalf("release stands for the commit as %v (%v), %v; want unseen, stale", onRelease, onReleaseFound, err)
	}
	for _, issue := range issues {
		rig.owe(
			OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: issue, Freshness: defaultBranch.Freshness},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: owedBranchCommit, IssueKey: issue, Freshness: onMainFound},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "release", SHA: owedBranchCommit, IssueKey: issue, Freshness: onReleaseFound},
		)
	}
	owed := rig.owed()
	if len(owed) != 3 {
		t.Fatalf("the stale owes left %+v owed, want three rows", owed)
	}
	for _, row := range owed {
		if !slices.Equal(row.issues, issues) || len(row.missing) != 0 {
			t.Fatalf("the owed row %s is owed by %v, %v of them missing, want both issues %v, each stale", row.key(), row.issues, row.missing, issues)
		}
	}

	rig.reconcile().runOnce(rig.ctx)

	for _, request := range []string{"GET /repos/acme/widgets", compareRead("main", owedBranchCommit), compareRead("release", owedBranchCommit)} {
		if sent := rig.count(request); sent != 1 {
			t.Errorf("the pass sent %s %d times, want once (every read: %v)", request, sent, rig.reads())
		}
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the pass left %+v owed, want none", left)
	}
	later := time.Now()
	if stored, err := ReadStoredDefaultBranch(rig.ctx, rig.pool, "acme/widgets", later); err != nil ||
		stored.Branch != "main" || !stored.Readable || stored.Freshness != AnswerFresh {
		t.Errorf("after the pass the stored default branch is %+v, %v; want main, readable, fresh", stored, err)
	}
	if answer, freshness, err := ReadStoredCommitOnBranch(rig.ctx, rig.pool, "acme/widgets", "main", owedBranchCommit, later); err != nil ||
		answer != BranchDoesNotCarry || freshness != AnswerFresh {
		t.Errorf("after the pass main stands for the commit as %v (%v), %v; want does not carry, fresh", answer, freshness, err)
	}
	if answer, freshness, err := ReadStoredCommitOnBranch(rig.ctx, rig.pool, "acme/widgets", "release", owedBranchCommit, later); err != nil ||
		answer != BranchUnseen || freshness != AnswerFresh {
		t.Errorf("after the pass release stands for the commit as %v (%v), %v; want unseen, fresh", answer, freshness, err)
	}
	for _, issue := range issues {
		if got := rig.landed(issue); len(got) != 0 {
			t.Errorf("the equal answers to stale owes woke %s with %v, want none", issue, got)
		}
	}
}

// An empty first lookup stores no head row, but completes an answer whose absence kept results
// unknown. Every issue that owed it must receive the completion event. A repeated equal answer,
// owed by reads that found it stale, wakes nobody.
func TestAnAnsweredEmptyCommitLookupWakesEveryOwingIssue(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issues := []string{seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)}
	rig.fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	for _, issue := range issues {
		rig.owe(OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: owedPullsCommit, IssueKey: issue})
	}
	before, err := ReadStoredCommitPulls(rig.ctx, rig.pool, "acme/widgets", owedPullsCommit, time.Now())
	if err != nil || before != AnswerMissing {
		t.Fatalf("before the lookup, the answered-read row is %v, %v; want missing", before, err)
	}
	rig.reconcile().runOnce(rig.ctx)
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the empty answer left %v owed, want none", left)
	}
	after, err := ReadStoredCommitPulls(rig.ctx, rig.pool, "acme/widgets", owedPullsCommit, time.Now())
	if err != nil || after != AnswerFresh {
		t.Errorf("the empty lookup's answered-read row is %v, %v; want fresh", after, err)
	}
	if heads := rig.text(`select count(*)::text from pull_request_heads`); heads != "0" {
		t.Errorf("the empty lookup stored %s head rows, want none", heads)
	}
	for _, issue := range issues {
		if got, want := rig.landed(issue), []string{"commit_pulls acme/widgets"}; !slices.Equal(got, want) {
			t.Errorf("the empty answer woke %s with %v, want %v", issue, got, want)
		}
	}
	// Later reads, past the answer's span, find it stale and owe it again.
	if _, err := rig.pool.Exec(rig.ctx, `update commit_pull_reads set not_before = now() - interval '1 second'`); err != nil {
		t.Fatalf("let the answer go stale: %v", err)
	}
	for _, issue := range issues {
		rig.owe(OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: owedPullsCommit, IssueKey: issue, Freshness: AnswerStale})
	}
	rig.reconcile().runOnce(rig.ctx)
	if sent := rig.count("GET /repos/acme/widgets/commits/" + owedPullsCommit + "/pulls"); sent != 2 {
		t.Errorf("the two passes read the commit's pull requests %d times, want twice", sent)
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the repeated empty answer left %v owed, want none", left)
	}
	for _, issue := range issues {
		if got, want := rig.landed(issue), []string{"commit_pulls acme/widgets"}; !slices.Equal(got, want) {
			t.Errorf("a repeated equal empty answer changed %s's wakes to %v, want %v", issue, got, want)
		}
	}
}

// A first lookup that names a pull request whose head is past the commit completes the commit's
// unknown answer and wakes every issue that owed it, once. The answer stands for
// CommitPullSettledFor, an hour. A repeated lookup with the same answer, owed by reads that found
// it stale, writes the pull request's head again (storeCommitPulls counts it among the rows
// written) and wakes nobody.
func TestABehindHeadCommitLookupWakesEveryOwingIssueOnce(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issues := []string{seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)}
	rig.fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"number": 7, "title": issues[0] + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/7",
			"state": "open", "merged": false, "updated_at": "2026-02-01T00:00:00Z",
			"head": map[string]any{"ref": "legion/" + issues[0], "sha": owedMergedHead, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main"},
		}})
	})
	owe := func(freshness Freshness) {
		for _, issue := range issues {
			rig.owe(OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: owedPullsCommit, IssueKey: issue, Freshness: freshness})
		}
	}
	wakes := []string{"commit_pulls acme/widgets"}

	owe(AnswerMissing)
	rig.reconcile().runOnce(rig.ctx)

	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the behind-head answer left %v owed, want none", left)
	}
	if got := rig.text(`select string_agg(format('%s#%s at %s', repo, number, head_sha), '; ') from pull_request_heads`); got != "acme/widgets#7 at "+owedMergedHead {
		t.Errorf("the lookup stored the heads %s, want acme/widgets#7 at %s", got, owedMergedHead)
	}
	if stands, err := ReadStoredCommitPulls(rig.ctx, rig.pool, "acme/widgets", owedPullsCommit, time.Now().Add(30*time.Minute)); err != nil || stands != AnswerFresh {
		t.Errorf("half an hour on, the behind-head answer stands %v, %v; want fresh for CommitPullSettledFor", stands, err)
	}
	for _, issue := range issues {
		if got := rig.landed(issue); !slices.Equal(got, wakes) {
			t.Errorf("the behind-head answer woke %s with %v, want %v", issue, got, wakes)
		}
	}

	// Later reads, past CommitPullSettledFor, find the answer stale and owe it again.
	if _, err := rig.pool.Exec(rig.ctx, `update commit_pull_reads set not_before = now() - interval '1 second'`); err != nil {
		t.Fatalf("let the answer go stale: %v", err)
	}
	owe(AnswerStale)
	rig.reconcile().runOnce(rig.ctx)

	if sent := rig.count("GET /repos/acme/widgets/commits/" + owedPullsCommit + "/pulls"); sent != 2 {
		t.Errorf("the two passes read the commit's pull requests %d times, want twice", sent)
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the repeated answer left %v owed, want none", left)
	}
	for _, issue := range issues {
		if got := rig.landed(issue); !slices.Equal(got, wakes) {
			t.Errorf("a repeated equal behind-head answer changed %s's wakes to %v, want %v", issue, got, wakes)
		}
	}
}

// TestARepeatedAnswerAtAClosedHeadWakesNobody: pull request 9 is closed with its head at
// owedPullsCommit, so no open or merged head stands there, and the answered read of the commit has
// gone stale. One issue's read found it stale and owes it again; another's found it missing (the
// control). GitHub names 9, closed, at the commit, as Dispatch holds it: the open and merged heads
// stored at the commit are none before and after the read, so the answer is the one the stale
// reader read and wakes it not; the missing reader is woken.
func TestARepeatedAnswerAtAClosedHeadWakesNobody(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	stale, missing := seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)
	updated := time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC)
	readAt := updated.Add(time.Hour)
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 9, HeadSHA: owedPullsCommit, HeadRef: "legion/" + stale, BaseRef: "main", State: "closed",
		IssueKey: &stale, AttributionSource: "branch", AttributionComplete: true,
		Title: stale + " the work", URL: "https://github.com/acme/widgets/pull/9", EventAt: &updated, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store pull request 9 closed at the commit: %v", err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ('acme/widgets', $1, now() - interval '1 second', true)
	`, owedPullsCommit); err != nil {
		t.Fatalf("store the stale answered read of the commit: %v", err)
	}
	rig.fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"number": 9, "title": stale + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/9",
			"state": "closed", "merged": false, "updated_at": updated.Format(time.RFC3339),
			"head": map[string]any{"ref": "legion/" + stale, "sha": owedPullsCommit, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base": map[string]any{"ref": "main"},
		}})
	})
	rig.owe(
		OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: owedPullsCommit, IssueKey: stale, Freshness: AnswerStale},
		OwedRead{Kind: OwedCommitPulls, Repo: "acme/widgets", SHA: owedPullsCommit, IssueKey: missing, Freshness: AnswerMissing},
	)

	rig.reconcile().runOnce(rig.ctx)

	if sent := rig.count("GET /repos/acme/widgets/commits/" + owedPullsCommit + "/pulls"); sent != 1 {
		t.Errorf("the pass read the commit's pull requests %d times, want once", sent)
	}
	if got := rig.landed(stale); len(got) != 0 {
		t.Errorf("the repeated answer woke %s, which read it stale, with %v: nothing it reads changed", stale, got)
	}
	if got, want := rig.landed(missing), []string{"commit_pulls acme/widgets"}; !slices.Equal(got, want) {
		t.Errorf("the answer woke %s, which read it missing, with %v, want %v", missing, got, want)
	}
}

// A compare read that answers no after a merge stored its commit's yes on the branch leaves the
// yes: branch_commits keeps a stored yes for good (writeBranchCommit), so the branch still carries
// the commit for the results read. The stand-in writes the merge's head, which seeds that yes
// (UpsertPullRequestHead), while it answers the compare, so the seed lands between the drain's
// read and its settlement.
func TestALateNoFromACompareKeepsTheYesAMergeStored(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
	rig.answerCompare("acme/widgets", func(string) (int, string) {
		if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: 61, HeadSHA: owedMergedHead, HeadRef: "legion/" + issue, BaseRef: "main",
			State: "merged", AttributionSource: "none", Title: "A change", URL: "https://github.com/acme/widgets/pull/61",
			MergeCommitSHA: owedBranchCommit,
		}); err != nil {
			t.Errorf("store the merge while GitHub answers the compare: %v", err)
		}
		return http.StatusOK, "diverged"
	})
	rig.owe(OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: owedBranchCommit, IssueKey: issue})

	rig.reconcile().runOnce(rig.ctx)

	if sent := rig.count(compareRead("main", owedBranchCommit)); sent != 1 {
		t.Fatalf("the pass sent the compare read %d times, want once", sent)
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the late no left %v owed, want none", left)
	}
	if got := rig.text(`select on_branch::text from branch_commits where repo = 'acme/widgets' and branch = 'main' and sha = $1`, owedBranchCommit); got != "true" {
		t.Errorf("after the late no, branch_commits holds %s for the merge commit on main, want the merge's true", got)
	}
	if answer, freshness, err := ReadStoredCommitOnBranch(rig.ctx, rig.pool, "acme/widgets", "main", owedBranchCommit, time.Now()); err != nil ||
		answer != BranchCarries || freshness != AnswerFresh {
		t.Errorf("after the late no, main of acme/widgets answers %v (%v), %v; want carries, fresh", answer, freshness, err)
	}
}

// The settlement takes the owner locks of the row's issues before it writes the answer it stores.
// A head write takes the owner locks of an attribution move and then seeds its merge's
// branch_commits row (UpsertPullRequestHead): a settlement that wrote that row before it took the
// locks would hold the row while it waited for an owner lock the head write held, and the head
// write would wait for the row, a cycle Postgres ends as a deadlock. This test is that head write.
// It holds HEAD-1's owner lock, lets the drain of a compare read HEAD-1 owes queue behind it
// (storetest.WaitForQueuedBehind, which watches the drain's one backend), writes the branch row
// the drain stores, which must not wait, and commits. The drain then settles the row.
func TestTheSettlementLocksTheOwingIssuesBeforeItWritesTheAnswer(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
	rig.answerCompare("acme/widgets", func(string) (int, string) { return http.StatusOK, "behind" })
	rig.owe(OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: owedBranchCommit, IssueKey: issue})

	holder, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatalf("begin the head write: %v", err)
	}
	defer func() { _ = holder.Rollback(rig.ctx) }()
	if err := store.LockOwner(rig.ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", issue, err)
	}
	drainPool, drainPID := oneConnectionPool(t, rig.pool)
	drained := make(chan error, 1)
	go func() {
		drained <- NewReconcile(drainPool, rig.client, events.NewBroker(), NewAttributor()).readOwedComparisonReads(rig.ctx, time.Now())
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, drainPID, drained); answered {
		t.Fatalf("the drain answered (%v) while this test held %s's owner lock", early, issue)
	}
	if err := writeBranchCommit(rig.ctx, holder, "acme/widgets", "main", owedBranchCommit, true, time.Now()); err != nil {
		t.Fatalf("the head write's seed behind %s's owner lock failed with %v: the drain held the branch row while it waited for the lock", issue, err)
	}
	if err := holder.Commit(rig.ctx); err != nil {
		t.Fatalf("commit the head write: %v", err)
	}
	if err := testwait.Receive(t, "the drain to finish once the head write committed", drained); err != nil {
		t.Fatalf("the drain once the head write committed: %v", err)
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the drain left %+v owed, want none: its settlement failed", left)
	}
	if got := rig.text(`select on_branch::text from branch_commits where repo = 'acme/widgets' and branch = 'main' and sha = $1`, owedBranchCommit); got != "true" {
		t.Errorf("branch_commits holds %s for the commit on main, want true", got)
	}
}

// An owed read of a merged pull request whose row another writer completed since the owe asks
// GitHub nothing more: the row holds the merge time and the merge commit the read was owed for.
// Here that writer is the pass's own head refresh, which runs before the owed reads and reads the
// unread merged row of #51 once. The test runs the pass's two steps one after the other, in the
// pass's order (runOnce), so it counts the reads of each. The settlement then deletes the owed row
// and wakes the issue that owed it.
func TestAnOwedMergeTheHeadRefreshCompletedIsSettledWithNoSecondRead(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 51, HeadSHA: owedMergedHead, HeadRef: "legion/" + issue, BaseRef: "main",
		State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
		Title: issue + " the work", URL: "https://github.com/acme/widgets/pull/51",
	}); err != nil {
		t.Fatalf("store pull request 51 merged and unread, with no merge time or commit: %v", err)
	}
	rig.fake.handle("GET /repos/acme/widgets/pulls/51", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 51, "title": issue + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/51",
			"state": "closed", "merged": true, "merged_at": "2026-02-02T00:00:00Z", "merge_commit_sha": owedMergeCommit,
			"updated_at": "2026-02-02T00:00:00Z",
			"head":       map[string]any{"ref": "legion/" + issue, "sha": owedMergedHead, "repo": map[string]any{"full_name": "acme/widgets"}},
			"base":       map[string]any{"ref": "main"},
		})
	})
	rig.fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	rig.owe(OwedRead{Kind: OwedMergedPullRequest, Repo: "acme/widgets", Number: 51, IssueKey: issue})

	reconcile, now := rig.reconcile(), time.Now()
	if err := reconcile.reconcilePullRequestHeads(rig.ctx, now); err != nil {
		t.Fatalf("refresh the pull request heads: %v", err)
	}
	if sent := rig.count("GET /repos/acme/widgets/pulls/51"); sent != 1 {
		t.Errorf("the head refresh read #51 %d times, want once (every read: %v)", sent, rig.reads())
	}
	if err := reconcile.readOwedComparisonReads(rig.ctx, now); err != nil {
		t.Fatalf("read the owed reads: %v", err)
	}
	if sent := rig.count("GET /repos/acme/widgets/pulls/51"); sent != 1 {
		t.Errorf("after the owed reads #51 was read %d times, want the head refresh's one alone (every read: %v)", sent, rig.reads())
	}
	if got := rig.text(`select format('%s merged %s', merge_commit_sha, (merged_at is not null)::text) from pull_request_heads where number = 51`); got != owedMergeCommit+" merged true" {
		t.Errorf("#51 is stored as %s, want %s merged true", got, owedMergeCommit)
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the pass left %+v owed, want none", left)
	}
	if got := rig.landed(issue); !slices.Equal(got, []string{"merged_pull_request acme/widgets"}) {
		t.Errorf("the completed merge woke %s with %v, want one merged_pull_request wake", issue, got)
	}
}

// The answer store, selected queue deletion and changed-answer wakes must commit atomically.
// A failure after the GitHub read must preserve the old answer; the next pass stores and wakes.
// Both issues read the stored release past its span and owe the read as stale, so only the
// changed answer, main, wakes them.
func TestAStopBetweenTheReadAndTheDrainStillWakesTheIssue(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issues := []string{seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)}
	rig.answerDefaultBranch()
	if _, err := rig.pool.Exec(rig.ctx, `
		insert into repository_default_branches (repo, branch, readable, read_at)
		values ('acme/widgets', 'release', true, now() - interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	for _, issue := range issues {
		rig.owe(OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: issue, Freshness: AnswerStale})
	}
	for _, statement := range []string{
		`create function refuse_test_read_wake() returns trigger language plpgsql as $$
		begin raise exception 'stop the owed-read settlement'; end $$`,
		`create trigger refuse_test_read_wake before insert on events for each row
		when (new.type = 'issue.github_read_landed') execute function refuse_test_read_wake()`,
	} {
		if _, err := rig.pool.Exec(rig.ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	rig.reconcile().runOnce(rig.ctx)
	if got := rig.text(`select format('%s %s', branch, readable::text) from repository_default_branches where repo = 'acme/widgets'`); got != "release true" {
		t.Fatalf("the failed settlement left the stored answer %s, want release true: the answer store must roll back too", got)
	}
	if left := rig.owed(); len(left) != 1 || left[0].reads != 1 {
		t.Fatalf("the failed transaction left %v, want one owed row with one failed attempt", left)
	}
	for _, issue := range issues {
		if got := rig.landed(issue); len(got) != 0 {
			t.Errorf("the failed transaction woke %s with %v, want none", issue, got)
		}
	}
	if _, err := rig.pool.Exec(rig.ctx, `drop trigger refuse_test_read_wake on events`); err != nil {
		t.Fatal(err)
	}
	rig.reconcile().runOnce(rig.ctx)
	if got := rig.text(`select branch from repository_default_branches where repo = 'acme/widgets'`); got != "main" {
		t.Errorf("the successful retry stored branch %s, want main", got)
	}
	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the successful retry left %v owed, want none", left)
	}
	for _, issue := range issues {
		if got, want := rig.landed(issue), []string{"default_branch acme/widgets"}; !slices.Equal(got, want) {
			t.Errorf("the retry after the committed store woke %s with %v, want %v", issue, got, want)
		}
	}
}

// The drain runs where delivery is not configured: with no delivery_settings row, a leased pass
// reads the owed row, stores the answer, deletes the row and wakes the issue, and records its read
// of GitHub as succeeded. The settings stay unwritten.
func TestTheDrainRunsWithNoDeliverySettings(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	issue := seedHeadIssue(t, rig.ctx, rig.pool, 1)
	rig.answerDefaultBranch()
	rig.owe(OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: issue})
	pass, reads := leasedReconciles(t, rig.ctx, rig.pool, rig.reconcile())

	pass()

	if left := rig.owed(); len(left) != 0 {
		t.Errorf("a pass with no delivery settings left %+v owed, want none", left)
	}
	if got := rig.text(`select format('%s %s', branch, readable::text) from repository_default_branches where repo = 'acme/widgets'`); got != "main true" {
		t.Errorf("a pass with no delivery settings stored the default branch as %s, want main true", got)
	}
	if got := rig.landed(issue); !slices.Equal(got, []string{"default_branch acme/widgets"}) {
		t.Errorf("a pass with no delivery settings woke %s with %v, want one default_branch wake", issue, got)
	}
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded {
		t.Errorf("the pass recorded %+v, want one succeeded %s attempt", got, githubreads.DeliveryReconcile)
	}
	if _, err := GetSettings(rig.ctx, rig.pool); !errors.Is(err, ErrNoSettings) {
		t.Errorf("GetSettings after the pass = %v, want ErrNoSettings: the pass writes no settings", err)
	}
}
