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
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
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
	return NewReconcile(r.pool, r.client, events.NewBroker(), unrenamed())
}

// owe is one results read's owe of owes.
func (r *owedReadsRig) owe(owes ...OwedRead) {
	r.t.Helper()
	if err := OweComparisonReads(r.ctx, r.pool, owes); err != nil {
		r.t.Fatalf("owe %+v: %v", owes, err)
	}
}

// owedRow is one row of comparison_reads_owed as a test reads it.
type owedRow struct {
	kind, repo, ref, sha string
	number               int
	issues               []string
	reads                int
	owedAt               time.Time
	revision             int64
}

// key is the row's key in short.
func (o owedRow) key() string {
	return fmt.Sprintf("%s %s ref=%q sha=%q number=%d", o.kind, o.repo, o.ref, o.sha, o.number)
}

// owed is every row of comparison_reads_owed, in key order, its issue keys sorted.
func (r *owedReadsRig) owed() []owedRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `
		select kind, repo, ref, sha, number, issue_keys, reads, owed_at, revision from comparison_reads_owed
		order by kind, repo, ref, sha, number`)
	if err != nil {
		r.t.Fatalf("read comparison_reads_owed: %v", err)
	}
	defer rows.Close()
	var owed []owedRow
	for rows.Next() {
		var row owedRow
		if err := rows.Scan(&row.kind, &row.repo, &row.ref, &row.sha, &row.number, &row.issues, &row.reads, &row.owedAt, &row.revision); err != nil {
			r.t.Fatalf("read an owed row: %v", err)
		}
		slices.Sort(row.issues)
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
// five issues. One reconcile pass reads each answer from GitHub once, by the stand-in's count of
// each answer's request, stores it, deletes every row, and appends one issue.github_read_landed
// of each kind to each issue. An owe adds no issue key past 1,000 to a row.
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
		if !slices.Equal(row.issues, issues) {
			t.Errorf("the owed row %s is owed by %v, want each of the five issues once: %v", row.key(), row.issues, issues)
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

	// The bound: two owes of 700 issue keys each, 300 of the second the first's, leave the row
	// owed by the 1,000 keys it held first.
	bounded := func(from, to int) []OwedRead {
		var owes []OwedRead
		for number := from; number < to; number++ {
			owes = append(owes, OwedRead{Kind: OwedDefaultBranch, Repo: "acme/bounded", IssueKey: fmt.Sprintf("BOUND-%d", number)})
		}
		return owes
	}
	rig.owe(bounded(0, 700)...)
	rig.owe(bounded(400, 1100)...)
	if got := rig.text(`select format('%s keys, through BOUND-%s', cardinality(issue_keys), (select max(substr(k, 7)::int) from unnest(issue_keys) k))
		from comparison_reads_owed where repo = 'acme/bounded'`); got != "1000 keys, through BOUND-999" {
		t.Errorf("a row owed by 1,100 issues holds %s, want the first 1000 keys, through BOUND-999", got)
	}
}

// One pass reads at most 100 owed rows: the default branch rows first, then the rows read the
// fewest times, then the rows owed longest. The pass's line says how many it read and how many it
// left owed. 103 rows are owed: three default branch rows read seven times, and 100 rows of a
// commit's place on a branch, each read 0, 1 or 2 times and owed at a moment of its own.
func TestTheDrainReadsAtMostOneHundredOwedReadsAPass(t *testing.T) {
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
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "main", SHA: limited},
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
	})

	t.Run("a refusal", func(t *testing.T) {
		t.Parallel()
		rig := newOwedReadsRig(t)
		rig.fake.answerInstallation("acme/gone", http.StatusNotFound)
		rig.fake.answerInstallation("acme/lost", http.StatusNotFound)
		rig.answerCompare("acme/widgets", func(string) (int, string) {
			return http.StatusForbidden, "Resource not accessible by integration"
		})
		if _, err := rig.pool.Exec(rig.ctx, `insert into repository_default_branches (repo, branch, readable, read_at)
			values ('acme/lost', 'trunk', true, now() - interval '1 hour')`); err != nil {
			t.Fatalf("store acme/lost's default branch: %v", err)
		}
		rig.owe(
			OwedRead{Kind: OwedDefaultBranch, Repo: "acme/gone"},
			OwedRead{Kind: OwedDefaultBranch, Repo: "acme/lost"},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/gone", Ref: "release", SHA: owedBranchCommit},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/lost", Ref: "trunk", SHA: owedBranchCommit},
			OwedRead{Kind: OwedCommitOnBranch, Repo: "acme/widgets", Ref: "deleted", SHA: owedBranchCommit},
			OwedRead{Kind: OwedCommitPulls, Repo: "acme/gone", SHA: owedPullsCommit},
			OwedRead{Kind: OwedCommitHolds, Repo: "acme/gone", Ref: owedMergeCommit, SHA: owedHoldsCommit},
			OwedRead{Kind: OwedMergedPullRequest, Repo: "acme/gone", Number: 9},
		)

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
	})
}

// An owe made while the drain reads a row gives the row a new revision, so the drain stores the
// answer it read and keeps the row, with the new revision and both issues' keys, for the next
// pass. HEAD-1 owed the read before the pass and is woken by the answer; HEAD-2's owe lands while
// the stand-in answers the read. The next pass reads the row again, finds the answer it stores
// unchanged, deletes the row and wakes nobody.
func TestAnOweMadeDuringTheReadStaysForTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newOwedReadsRig(t)
	first, second := seedHeadIssue(t, rig.ctx, rig.pool, 1), seedHeadIssue(t, rig.ctx, rig.pool, 2)
	var once sync.Once
	rig.fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() {
			if err := OweComparisonReads(context.WithoutCancel(r.Context()), rig.pool, []OwedRead{
				{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: second},
			}); err != nil {
				t.Errorf("owe the read while GitHub answers it: %v", err)
			}
		})
		mustEncode(t, w, map[string]any{"default_branch": "main"})
	})
	rig.owe(OwedRead{Kind: OwedDefaultBranch, Repo: "acme/widgets", IssueKey: first})
	before := rig.owed()

	rig.reconcile().runOnce(rig.ctx)

	after := rig.owed()
	if len(before) != 1 || len(after) != 1 || after[0].revision <= before[0].revision ||
		!slices.Equal(after[0].issues, []string{first, second}) || after[0].reads != 0 {
		t.Fatalf("the row owed while the drain read it is %+v (before the pass %+v), want it kept with a newer revision, owed by %s and %s, and no read more",
			after, before, first, second)
	}
	if got := rig.text(`select format('%s %s', branch, readable::text) from repository_default_branches where repo = 'acme/widgets'`); got != "main true" {
		t.Errorf("the answer read while the owe landed is stored as %s, want main true", got)
	}
	if got := rig.landed(first); !slices.Equal(got, []string{"default_branch acme/widgets"}) {
		t.Errorf("%s, which owed the read before it began, was woken with %v, want one default_branch wake", first, got)
	}

	rig.reconcile().runOnce(rig.ctx)

	if left := rig.owed(); len(left) != 0 {
		t.Errorf("the next pass left %+v owed, want none", left)
	}
	if sent := rig.count("GET /repos/acme/widgets"); sent != 2 {
		t.Errorf("the two passes read the default branch %d times, want twice", sent)
	}
	if got := rig.landed(second); len(got) != 0 {
		t.Errorf("the next pass stored the answer unchanged and woke %s with %v, want nothing", second, got)
	}
	if got := rig.landed(first); len(got) != 1 {
		t.Errorf("the next pass stored the answer unchanged and woke %s again: %v", first, got)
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
