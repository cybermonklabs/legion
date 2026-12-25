package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const failedReadPasses = 15

type movingLease struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	fake      *fakeGitHub
	leases    duty.Leases
	start     time.Time
	reconcile *Reconcile
}

func newMovingLease(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) *movingLease {
	t.Helper()
	lease := &movingLease{t: t, ctx: ctx, pool: pool, fake: fake, leases: deliveryTestLeases(t, pool),
		start: time.Now().UTC().Truncate(time.Microsecond)}
	if span := lease.at(failedReadPasses - 1).Sub(lease.at(0)); span <= ParentPullRequestReadEvery {
		t.Fatalf("premise: %d passes span %s, want more than one read period, %s", failedReadPasses, span, ParentPullRequestReadEvery)
	}
	return lease
}

func (m *movingLease) at(pass int) time.Time {
	return m.start.Add(time.Duration(pass) * ReconcileInterval)
}

func (m *movingLease) pass(pass int) {
	m.t.Helper()
	if m.reconcile == nil || pass%4 == 1 {
		m.reconcile = NewReconcile(m.pool, m.fake.newTestClient(), nil, NewAttributor())
		m.reconcile.log = silentLog
	}
	at := m.at(pass)
	m.reconcile.clock = clocktest.WithNow(clock.Real(), func() time.Time { return at })
	if !duty.Exclusive(m.ctx, silentLog, m.leases, deliveryReconcileLease, at, duty.LeasePeriod(m.reconcile.tickInterval()), m.reconcile.runOnce) {
		m.t.Fatalf("pass %d, due %s, did not run under the lease", pass+1, at)
	}
}

func readFailedAt(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (failedAt, checkedAt *time.Time) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select read_failed_at, checked_at from pull_request_heads where repo = $1 and number = $2`,
		repo, number).Scan(&failedAt, &checkedAt); err != nil {
		t.Fatalf("read the failed read of %s#%d: %v", repo, number, err)
	}
	return failedAt, checkedAt
}

func requireOldestFailureFirst(t *testing.T, ctx context.Context, pool *store.Pool, what string, listed []PullRequestHead) {
	t.Helper()
	var last *time.Time
	for place, head := range listed {
		failedAt, checkedAt := readFailedAt(t, ctx, pool, head.Repo, head.Number)
		if failedAt != nil && checkedAt != nil && !failedAt.After(*checkedAt) {
			failedAt = nil
		}
		switch {
		case failedAt == nil && last != nil:
			t.Fatalf("%s lists %s#%d, whose last read did not fail, at place %d, after a row whose read failed at %s",
				what, head.Repo, head.Number, place, last)
		case failedAt != nil && last != nil && failedAt.Before(*last):
			t.Fatalf("%s lists %s#%d, whose read failed at %s, at place %d, after a row whose read failed later, at %s",
				what, head.Repo, head.Number, failedAt, place, last)
		}
		if failedAt != nil {
			last = failedAt
		}
	}
}

// TestRuleArmRowsThatFailEveryReadLeaveTheBatchToTheRest: a full batch of the head pass's rule arm
// (RejudgedHeadsPerPass) of incomplete merged rows whose reads GitHub fails at every pass with a
// 500, which writes neither a stamp nor the row, half of them the repository's own and half merged
// parent rows read through the fork, sort before one healthy merged parent row, read longest ago
// last. The reconcile's leased pass runs every five minutes for longer than one read period, and the
// lease moves to a fresh Reconcile, as to another process, at the second pass and at every fourth
// after it. The first pass's head refresh reads the failing rows alone. The second reads the healthy
// row, which its read proves, and the failing rows that fill the rest of the batch. Every later pass
// reads every failing row again, each left in the rule arm, and lists them oldest failure first: the
// row the second pass left out leads the third pass's list.
func TestRuleArmRowsThatFailEveryReadLeaveTheBatchToTheRest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const ownRepo = "acme/widgets"
	firstOwn, firstParent := 101, 101+RejudgedHeadsPerPass/2
	healthy := firstOwn + RejudgedHeadsPerPass
	repoOf := func(number int) string {
		if number < firstParent {
			return ownRepo
		}
		return parentRepo
	}
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, read_via, event_at, checked_at, attribution_rule, attribution_complete, merge_commit_sha, merged_at)
		select repo, n, lpad(to_hex(n), 40, '0'), 'fix', 'main', 'merged', $3, 'commit_message', 'Tidy the popup',
			'https://github.com/' || repo || '/pull/' || n, case when repo = $1 then $2 end, '2026-12-11T08:00:00Z',
			case when n = $6 then $7::timestamptz - interval '1 day' else $7::timestamptz - interval '3 days' + n * interval '1 second' end,
			$8, false, lpad(to_hex(40960 + n), 40, '0'), '2026-12-11T08:00:00Z'
		from generate_series($4::integer, $6::integer) n,
			lateral (select case when n < $5 then 'acme/widgets' else $1 end as repo) r
	`, parentRepo, forkRepo, issue, firstOwn, firstParent, healthy, readAt, wholeReadJudgedRule); err != nil {
		t.Fatalf("store the rule arm's rows: %v", err)
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	reads := &parentReads{}
	for _, repo := range []string{ownRepo, parentRepo} {
		fake.handle("GET /repos/"+repo+"/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
			number, _ := strconv.Atoi(r.PathValue("number"))
			reads.add(fmt.Sprintf("%s#%d", repo, number), installationIDFromToken(r))
			if number != healthy {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"message":"Server Error"}`)
				return
			}
			mustEncode(t, w, mergedParentPullJSON(number, fmt.Sprintf("%040x", number)))
		})
	}
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, healthy), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: fmt.Sprintf("%040x", healthy), Message: "fix: the popup\n\nDispatch: " + issue}}))
	})
	readsOf := func(number int) int { return len(reads.of(fmt.Sprintf("%s#%d", repoOf(number), number))) }
	lease := newMovingLease(t, ctx, pool, fake)
	listed := func(pass int) []PullRequestHead {
		t.Helper()
		heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the heads pass %d reads: %v", pass+1, err)
		}
		requireOldestFailureFirst(t, ctx, pool, fmt.Sprintf("the head pass of pass %d", pass+1), heads)
		return heads
	}

	listed(0)
	lease.pass(0)
	if got := readsOf(healthy); got != 0 {
		t.Fatalf("premise: the first pass read the healthy row %d times; want none, the failing rows sorting first fill the rule arm", got)
	}
	for number := firstOwn; number < healthy; number++ {
		if got := readsOf(number); got != 1 {
			t.Fatalf("premise: the first pass read failing row %s#%d %d times; want once", repoOf(number), number, got)
		}
	}
	listed(1)
	lease.pass(1)
	if got := readsOf(healthy); got != 1 {
		t.Fatalf("after the second pass, a fresh Reconcile's, the healthy row was read %d times; want once: rows whose reads failed go after it in every process", got)
	}
	var proof struct {
		complete, marked bool
		checkedAt        *time.Time
		rule             int
		issueKey         *string
	}
	if err := pool.QueryRow(ctx, `
		select attribution_complete, attribution_whole_read_at is not null, checked_at, attribution_rule, issue_key
		from pull_request_heads where repo = $1 and number = $2
	`, parentRepo, healthy).Scan(&proof.complete, &proof.marked, &proof.checkedAt, &proof.rule, &proof.issueKey); err != nil {
		t.Fatalf("read (%s, %d): %v", parentRepo, healthy, err)
	}
	if !proof.complete || !proof.marked || proof.checkedAt == nil || !proof.checkedAt.Equal(lease.at(1)) ||
		proof.rule != AttributionRuleVersion || creditedTo(proof.issueKey) != issue {
		t.Fatalf("after its read (%s, %d) = %+v; want it complete and marked, read at the pass's moment %s at rule %d, credited to %s",
			parentRepo, healthy, proof, lease.at(1), AttributionRuleVersion, issue)
	}
	leftOut := 0
	for number := firstOwn; number < healthy; number++ {
		if readsOf(number) == 1 {
			if leftOut != 0 {
				t.Fatalf("the second pass left out failing rows #%d and #%d; want one, the healthy row taking its place", leftOut, number)
			}
			leftOut = number
		}
	}
	for pass := 2; pass < failedReadPasses; pass++ {
		heads := listed(pass)
		if pass == 2 && (len(heads) == 0 || heads[0].Number != leftOut) {
			t.Fatalf("the third pass lists %v first; want %s#%d, which the second pass left out, its failure the oldest",
				heads[:min(1, len(heads))], repoOf(leftOut), leftOut)
		}
		before := map[int]int{}
		for number := firstOwn; number < healthy; number++ {
			before[number] = readsOf(number)
		}
		lease.pass(pass)
		for number := firstOwn; number < healthy; number++ {
			if got := readsOf(number) - before[number]; got != 1 {
				t.Errorf("pass %d read failing row %s#%d %d times; want once: a failing row is read where the batch has room", pass+1, repoOf(number), number, got)
			}
		}
	}
	for number := firstOwn; number < healthy; number++ {
		failedAt, checkedAt := readFailedAt(t, ctx, pool, repoOf(number), number)
		if failedAt == nil || !failedAt.Equal(lease.at(failedReadPasses-1)) || checkedAt == nil || checkedAt.After(readAt) {
			t.Errorf("failing row %s#%d after the passes failed its read at %v and is read at %v; want its read failed at the last pass's moment %s and the read time it was stored with",
				repoOf(number), number, failedAt, checkedAt, lease.at(failedReadPasses-1))
		}
	}
	if got := readsOf(healthy); got != 1 {
		t.Errorf("after %d passes the healthy row was read %d times; want once, its read proved it", failedReadPasses, got)
	}
}

// TestAFailedHeadReadKeepsAProvenRowsMarker: a row this build proved, complete and marked, that a
// raised rule brings back to the head pass's rule arm, fails its read with a 500. The pass writes
// its moment on the row as its failed read and nothing else: the row stays complete and marked at
// the rule and read time it held, since the failed read changes no input of its credit.
func TestAFailedHeadReadKeepsAProvenRowsMarker(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 971)
	readAt := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	proven := historyWrite(971, &issue, sourceCommitMessage, fmt.Sprintf("%040x", 971), "main", readAt,
		&commitKeys{trailers: []string{issue}, mentions: []string{issue}}, true)
	if err := UpsertPullRequestHead(ctx, pool, nil, proven); err != nil {
		t.Fatalf("prove #971: %v", err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`,
		proven.Repo, proven.Number, AttributionRuleVersion-1); err != nil {
		t.Fatalf("judge #971 under the rule before this build's: %v", err)
	}
	type row struct {
		complete, marked bool
		rule             int
		checkedAt        *time.Time
	}
	read := func() row {
		t.Helper()
		var got row
		if err := pool.QueryRow(ctx, `
			select attribution_complete, attribution_whole_read_at is not null, attribution_rule, checked_at
			from pull_request_heads where repo = $1 and number = $2
		`, proven.Repo, proven.Number).Scan(&got.complete, &got.marked, &got.rule, &got.checkedAt); err != nil {
			t.Fatalf("read #971: %v", err)
		}
		return got
	}
	if got := read(); !got.complete || !got.marked || !offered(t, ctx, pool, proven.Number) {
		t.Fatalf("premise: #971 = %+v, offered %v; want it complete and marked, and offered by the rule arm", got, offered(t, ctx, pool, proven.Number))
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/971", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.log = silentLog
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
		t.Fatalf("the head pass: %v", err)
	}
	if failedAt, _ := readFailedAt(t, ctx, pool, proven.Repo, proven.Number); failedAt == nil || !failedAt.Equal(now) {
		t.Errorf("#971 failed its read at %v; want the pass's moment %s", failedAt, now)
	}
	if got := read(); !got.complete || !got.marked || got.rule != AttributionRuleVersion-1 || got.checkedAt == nil || !got.checkedAt.Equal(readAt) {
		t.Errorf("#971 after its failed read = %+v; want it complete and marked at rule %d, read at %s", got, AttributionRuleVersion-1, readAt)
	}
}

// TestAFailedParentReadMarksOnlyTheRowItListed: the parent pull requests step lists four merged
// parent rows unread, and GitHub holds each read while the test writes over three of the rows: one
// moves to another head, one no longer reads through the fork, and another read stamps one read at
// a moment before the pass's, as a results read that began earlier does. GitHub then fails the four
// reads with a 500. The step writes the failure, at the pass's moment, on the row it listed alone,
// and the three changed rows hold none, so a later pass lists each with the rows no read failed.
func TestAFailedParentReadMarksOnlyTheRowItListed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const listedRow, movedHead, noFork, stamped = 61, 62, 63, 64
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_source, title, url,
			read_via, event_at, attribution_rule, attribution_complete, merge_commit_sha, merged_at)
		select $1, n, lpad(to_hex(n), 40, '0'), 'fix', 'main', 'merged', 'none', 'Tidy the popup',
			'https://github.com/' || $1 || '/pull/' || n, $2, '2026-12-11T08:00:00Z', $3, false,
			lpad(to_hex(40960 + n), 40, '0'), '2026-12-11T08:00:00Z'
		from generate_series($4::integer, $5::integer) n
	`, parentRepo, forkRepo, AttributionRuleVersion, listedRow, stamped); err != nil {
		t.Fatalf("store (%s, %d..%d): %v", parentRepo, listedRow, stamped, err)
	}
	fake := newFakeGitHub(t)
	held, release := make(chan int, 4), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	fake.handle("GET /repos/upstream/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		held <- number
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.log = silentLog
	now := time.Now().UTC().Truncate(time.Microsecond)

	stepped := make(chan error, 1)
	go func() { stepped <- reconcile.ReadParentPullRequests(ctx, now) }()
	for range 4 {
		testwait.Receive(t, "the step's read of a merged parent row", held)
	}
	for _, write := range []struct {
		number    int
		statement string
	}{
		{movedHead, `update pull_request_heads set head_sha = lpad(to_hex(4096 + number), 40, '0') where repo = $1 and number = $2`},
		{noFork, `update pull_request_heads set read_via = null where repo = $1 and number = $2`},
	} {
		if _, err := pool.Exec(ctx, write.statement, parentRepo, write.number); err != nil {
			t.Fatalf("write (%s, %d) while its read is out: %v", parentRepo, write.number, err)
		}
	}
	if err := MarkPullRequestHeadChecked(ctx, silentLog, pool, parentRepo, stamped, now.Add(-time.Minute), nil); err != nil {
		t.Fatalf("stamp (%s, %d) read while the step's read is out: %v", parentRepo, stamped, err)
	}
	letGo()
	if err := testwait.Receive(t, "the step to end", stepped); err != nil {
		t.Fatalf("the step answered %v; want no error: a row's failed read is the row's failure", err)
	}
	if failedAt, _ := readFailedAt(t, ctx, pool, parentRepo, listedRow); failedAt == nil || !failedAt.Equal(now) {
		t.Errorf("(%s, %d), unchanged while its read was out, failed its read at %v; want the pass's moment %s", parentRepo, listedRow, failedAt, now)
	}
	for _, number := range []int{movedHead, noFork, stamped} {
		if failedAt, _ := readFailedAt(t, ctx, pool, parentRepo, number); failedAt != nil {
			t.Errorf("(%s, %d), written over while its read was out, failed its read at %v; want no failure on a row the step did not list", parentRepo, number, failedAt)
		}
	}
}

type staleHeadRow struct {
	repo, state string
	number      int
	checkedAt   *time.Time
}

func storeStaleHeadRow(t *testing.T, ctx context.Context, pool *store.Pool, issue string, row staleHeadRow) {
	t.Helper()
	readVia, mergeCommit, mergedAt := "", "", (*time.Time)(nil)
	if row.repo == parentRepo {
		readVia = forkRepo
	}
	if row.state == "merged" {
		at := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
		mergeCommit, mergedAt = fmt.Sprintf("%040x", 0xa000+row.number), &at
	}
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, read_via, event_at, checked_at, attribution_rule, attribution_complete, merge_commit_sha, merged_at)
		values ($1, $2, $3, 'fix', 'main', $4, $5, 'commit_message', 'Tidy the popup', $6, nullif($7, ''),
			'2026-12-11T08:00:00Z', $8, $9, false, $10, $11)
	`, row.repo, row.number, fmt.Sprintf("%040x", row.number), row.state, issue,
		fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, row.number), readVia, row.checkedAt, wholeReadJudgedRule,
		mergeCommit, mergedAt); err != nil {
		t.Fatalf("store (%s, %d): %v", row.repo, row.number, err)
	}
}

func widgetsPullJSON(number int) map[string]any {
	return map[string]any{
		"number": number, "title": "Tidy the popup", "body": "",
		"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"state":    "open", "merged": false, "updated_at": "2026-12-11T09:00:00Z",
		"head": map[string]any{"ref": "fix", "sha": fmt.Sprintf("%040x", number), "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/widgets"}},
	}
}

func writeServerError(w http.ResponseWriter) {
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprint(w, `{"message":"Server Error"}`)
}

func writeRateLimit(w http.ResponseWriter) {
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
}

func listedNumbers(heads []PullRequestHead) []int {
	numbers := make([]int, len(heads))
	for index, head := range heads {
		numbers[index] = head.Number
	}
	return numbers
}

// TestFailingUnreadRowsLeaveTheHeadPassToTheRuleArm: as many unread rows as the head pass's limit
// (PullRequestHeadBatch), whose reads GitHub fails at every pass with a 500, beside one healthy
// incomplete merged parent row of the rule arm. The first pass reads the unread rows, which fill
// its limit. The second, a fresh Reconcile's, lists the healthy rule-arm row first, since its last
// read did not fail, reads and proves it, and fills the rest with the failing unread rows; the
// third lists the failing row the second left out first, its failure the oldest, and the fourth
// reads every failing row again.
func TestFailingUnreadRowsLeaveTheHeadPassToTheRuleArm(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	first := 2001
	healthy := first + PullRequestHeadBatch
	for number := first; number < healthy; number++ {
		storeStaleHeadRow(t, ctx, pool, issue, staleHeadRow{repo: "acme/widgets", state: "open", number: number})
	}
	checked := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Microsecond)
	storeStaleHeadRow(t, ctx, pool, issue, staleHeadRow{repo: parentRepo, state: "merged", number: healthy, checkedAt: &checked})
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	reads := &parentReads{}
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		reads.add("acme/widgets#"+r.PathValue("number"), installationIDFromToken(r))
		writeServerError(w)
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, healthy), func(w http.ResponseWriter, r *http.Request) {
		reads.add(fmt.Sprintf("%s#%d", parentRepo, healthy), installationIDFromToken(r))
		mustEncode(t, w, mergedParentPullJSON(healthy, fmt.Sprintf("%040x", healthy)))
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, healthy), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: fmt.Sprintf("%040x", healthy), Message: "fix: the popup\n\nDispatch: " + issue}}))
	})
	readsOf := func(number int) int {
		if number == healthy {
			return len(reads.of(fmt.Sprintf("%s#%d", parentRepo, number)))
		}
		return len(reads.of(fmt.Sprintf("acme/widgets#%d", number)))
	}
	lease := newMovingLease(t, ctx, pool, fake)
	listed := func(pass int) []PullRequestHead {
		t.Helper()
		heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the heads pass %d reads: %v", pass+1, err)
		}
		requireOldestFailureFirst(t, ctx, pool, fmt.Sprintf("the head pass of pass %d", pass+1), heads)
		return heads
	}

	listed(0)
	lease.pass(0)
	if got := readsOf(healthy); got != 0 {
		t.Fatalf("premise: the first pass read the healthy rule-arm row %d times; want none, the unread rows filling its limit", got)
	}
	listed(1)
	lease.pass(1)
	if got := readsOf(healthy); got != 1 {
		t.Fatalf("after the second pass, a fresh Reconcile's, the healthy rule-arm row was read %d times; want once: unread rows whose reads failed go after it", got)
	}
	var complete bool
	var stampedAt *time.Time
	if err := pool.QueryRow(ctx, `select attribution_complete, checked_at from pull_request_heads where repo = $1 and number = $2`,
		parentRepo, healthy).Scan(&complete, &stampedAt); err != nil {
		t.Fatalf("read (%s, %d): %v", parentRepo, healthy, err)
	}
	if !complete || stampedAt == nil || !stampedAt.Equal(lease.at(1)) {
		t.Fatalf("after its read (%s, %d) is complete %v, read at %v; want it complete and read at the pass's moment %s", parentRepo, healthy, complete, stampedAt, lease.at(1))
	}
	leftOut := 0
	for number := first; number < healthy; number++ {
		if readsOf(number) == 1 {
			if leftOut != 0 {
				t.Fatalf("the second pass left out failing rows #%d and #%d; want one, the healthy row taking its place", leftOut, number)
			}
			leftOut = number
		}
	}
	for pass := 2; pass < 4; pass++ {
		heads := listed(pass)
		if pass == 2 && (len(heads) == 0 || heads[0].Number != leftOut) {
			t.Fatalf("the third pass lists %v first; want #%d, which the second pass left out, its failure the oldest", listedNumbers(heads[:min(1, len(heads))]), leftOut)
		}
		before := map[int]int{}
		for number := first; number < healthy; number++ {
			before[number] = readsOf(number)
		}
		lease.pass(pass)
		for number := first; number < healthy; number++ {
			if got := readsOf(number) - before[number]; got != 1 {
				t.Errorf("pass %d read failing unread row #%d %d times; want once", pass+1, number, got)
			}
		}
	}
}

// TestAHeadReadThatLeavesTheRowUnreadIsAFailedRead: the head pass reads three rows whose pull
// request GitHub answers and whose history it fails with a 500: an unread row, a row of the rule
// arm, and an incomplete merged parent row of the rule arm. Each read leaves its row unread, and
// the pass writes its moment on the row as its failed read, so the term that takes the row next,
// the unread term or the parent pull requests step, lists it after a row no read has tried.
func TestAHeadReadThatLeavesTheRowUnreadIsAFailedRead(t *testing.T) {
	t.Parallel()
	checked := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Microsecond)
	for _, tc := range []struct {
		name  string
		row   staleHeadRow
		after staleHeadRow
	}{
		{"an unread row", staleHeadRow{repo: "acme/widgets", state: "open", number: 71}, staleHeadRow{repo: "acme/widgets", state: "open", number: 72}},
		{"a row of the rule arm", staleHeadRow{repo: "acme/widgets", state: "open", number: 73, checkedAt: &checked},
			staleHeadRow{repo: "acme/widgets", state: "open", number: 74}},
		{"a merged parent row of the rule arm", staleHeadRow{repo: parentRepo, state: "merged", number: 75, checkedAt: &checked},
			staleHeadRow{repo: parentRepo, state: "merged", number: 76}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			storeStaleHeadRow(t, ctx, pool, issue, tc.row)
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			pull := widgetsPullJSON(tc.row.number)
			if tc.row.repo == parentRepo {
				pull = mergedParentPullJSON(tc.row.number, fmt.Sprintf("%040x", tc.row.number))
			}
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", tc.row.repo, tc.row.number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, pull)
			})
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", tc.row.repo, tc.row.number), func(w http.ResponseWriter, _ *http.Request) {
				writeServerError(w)
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			reconcile.log = silentLog
			now := time.Now().UTC().Truncate(time.Microsecond)
			if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
				t.Fatalf("the head pass: %v", err)
			}
			failedAt, checkedAt := readFailedAt(t, ctx, pool, tc.row.repo, tc.row.number)
			if checkedAt != nil || failedAt == nil || !failedAt.Equal(now) {
				t.Fatalf("(%s, %d) after the pass is read at %v and failed its read at %v; want it unread, its read failed at the pass's moment %s",
					tc.row.repo, tc.row.number, checkedAt, failedAt, now)
			}
			storeStaleHeadRow(t, ctx, pool, issue, tc.after)
			var heads []PullRequestHead
			var err error
			if tc.row.repo == parentRepo {
				heads, err = listDueParentPullRequests(ctx, pool, now.Add(5*time.Minute-ParentPullRequestReadEvery), ParentPullRequestBatch)
			} else {
				heads, err = ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
			}
			if err != nil {
				t.Fatalf("list the next pass's rows: %v", err)
			}
			if got, want := listedNumbers(heads), []int{tc.after.number, tc.row.number}; !slices.Equal(got, want) {
				t.Errorf("the next pass lists %v; want %v: #%d, which no read has tried, before #%d, whose read failed", got, want, tc.after.number, tc.row.number)
			}
		})
	}
}

// TestARateLimitedReadKeepsTheRowsFailedRead: a row of each of the reconcile's selectors fails its
// read with a 500 at one pass and meets a rate limit at the next. The rate limit ends that pass's
// batch and is answered as the pass's error, and it is no failure of the row: the row keeps the
// failure the earlier pass wrote, its read time and its place in its selector's list.
func TestARateLimitedReadKeepsTheRowsFailedRead(t *testing.T) {
	t.Parallel()
	checked := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Microsecond)
	for _, tc := range []struct {
		name string
		row  staleHeadRow
	}{
		{"the head pass's rule arm", staleHeadRow{repo: "acme/widgets", state: "merged", number: 81, checkedAt: &checked}},
		{"the head pass's unread term", staleHeadRow{repo: "acme/widgets", state: "open", number: 82}},
		{"the parent pull requests step", staleHeadRow{repo: parentRepo, state: "merged", number: 83}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			storeStaleHeadRow(t, ctx, pool, issue, tc.row)
			fake := newFakeGitHub(t)
			var limited atomic.Bool
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", tc.row.repo, tc.row.number), func(w http.ResponseWriter, _ *http.Request) {
				if limited.Load() {
					writeRateLimit(w)
					return
				}
				writeServerError(w)
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			reconcile.log = silentLog
			pass := func(at time.Time) error {
				if tc.row.repo == parentRepo {
					return reconcile.ReadParentPullRequests(ctx, at)
				}
				return reconcile.reconcilePullRequestHeads(ctx, at)
			}
			listed := func(at time.Time) bool {
				t.Helper()
				var heads []PullRequestHead
				var err error
				if tc.row.repo == parentRepo {
					heads, err = listDueParentPullRequests(ctx, pool, at.Add(-ParentPullRequestReadEvery), ParentPullRequestBatch)
				} else {
					heads, err = ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
				}
				if err != nil {
					t.Fatalf("list the rows due a read: %v", err)
				}
				return slices.Equal(listedNumbers(heads), []int{tc.row.number})
			}
			failed := time.Now().UTC().Truncate(time.Microsecond).Add(-5 * time.Minute)
			if err := pass(failed); err != nil {
				t.Fatalf("the pass whose read GitHub fails with a 500: %v", err)
			}
			if failedAt, _ := readFailedAt(t, ctx, pool, tc.row.repo, tc.row.number); failedAt == nil || !failedAt.Equal(failed) {
				t.Fatalf("premise: (%s, %d) failed its read at %v; want the pass's moment %s", tc.row.repo, tc.row.number, failedAt, failed)
			}
			limited.Store(true)
			now := failed.Add(5 * time.Minute)
			if err := pass(now); err == nil {
				t.Fatal("the pass that met a rate limit answered no error; want the rate limit")
			} else if _, isLimit := githubapp.AsRateLimit(err); !isLimit {
				t.Fatalf("the pass that met a rate limit answered %v; want the rate limit", err)
			}
			failedAt, checkedAt := readFailedAt(t, ctx, pool, tc.row.repo, tc.row.number)
			if failedAt == nil || !failedAt.Equal(failed) || !sameReadTime(checkedAt, tc.row.checkedAt) {
				t.Errorf("(%s, %d) after the rate limit failed its read at %v and is read at %v; want its read failed at %s, as the 500 left it, and its read time %v",
					tc.row.repo, tc.row.number, failedAt, checkedAt, failed, tc.row.checkedAt)
			}
			if !listed(now.Add(5 * time.Minute)) {
				t.Errorf("(%s, %d) is not listed for the next pass; want it read again", tc.row.repo, tc.row.number)
			}
		})
	}
}

func sameReadTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

// TestAReadRefusedForGoodStampsAParentRow: the parent pull requests step reads a parent row whose
// pull request GitHub answers gone (404), or whose history it refuses for good (422). A merged row
// whose earlier read failed is stamped read at the pass's moment, which clears its failure, and is
// not due again; an open row is stamped and due again a read period on, with no failure.
func TestAReadRefusedForGoodStampsAParentRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   string
		history bool
	}{
		{"a merged row whose pull request is gone", "merged", false},
		{"a merged row whose history is refused", "merged", true},
		{"an open row whose pull request is gone", "open", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const number = 91
			start := time.Now().UTC().Truncate(time.Microsecond)
			row := staleHeadRow{repo: parentRepo, state: tc.state, number: number}
			if tc.state == "open" {
				readAgo := start.Add(-2 * time.Hour)
				row.checkedAt = &readAgo
			}
			storeStaleHeadRow(t, ctx, pool, issue, row)
			fake := newFakeGitHub(t)
			var refused atomic.Bool
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				switch {
				case !refused.Load():
					writeServerError(w)
				case tc.history:
					mustEncode(t, w, mergedParentPullJSON(number, fmt.Sprintf("%040x", number)))
				default:
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
				}
			})
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"message":"Unprocessable Entity"}`)
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			reconcile.log = silentLog
			if err := reconcile.ReadParentPullRequests(ctx, start); err != nil {
				t.Fatalf("the step whose read GitHub fails with a 500: %v", err)
			}
			failedAt, _ := readFailedAt(t, ctx, pool, parentRepo, number)
			if tc.state == "merged" && (failedAt == nil || !failedAt.Equal(start)) {
				t.Fatalf("premise: the merged (%s, %d) failed its read at %v; want the pass's moment %s", parentRepo, number, failedAt, start)
			}
			refused.Store(true)
			now := start.Add(ParentPullRequestReadEvery + time.Minute)
			if err := reconcile.ReadParentPullRequests(ctx, now); err != nil {
				t.Fatalf("the step whose read GitHub refuses for good: %v", err)
			}
			failedAt, checkedAt := readFailedAt(t, ctx, pool, parentRepo, number)
			if checkedAt == nil || !checkedAt.Equal(now) {
				t.Fatalf("(%s, %d) after the refusal is read at %v; want it stamped at the pass's moment %s", parentRepo, number, checkedAt, now)
			}
			if failedAt != nil {
				t.Errorf("(%s, %d) after the refusal failed its read at %v; want no failure on a row the step stamped", parentRepo, number, failedAt)
			}
			if dueParentRow(t, ctx, pool, number, now.Add(5*time.Minute)) {
				t.Errorf("(%s, %d) is due the next pass; want the stamp to end its reads", parentRepo, number)
			}
			if due := dueParentRow(t, ctx, pool, number, now.Add(ParentPullRequestReadEvery+time.Minute)); due != (tc.state == "open") {
				t.Errorf("(%s, %d) is due a read period on: %v; want %v, an open row read again each period", parentRepo, number, due, tc.state == "open")
			}
		})
	}
}

// TestALaterReadEndsAFailedRead: in the head pass's rule arm, #3001 and #3003 fail their reads
// with a 500. The release before then stamps #3001 read, at its own rule, below this build's, and
// names no failed read; #3002, stamped after it and never failed, joins the arm. The arm lists
// #3001 and #3002 by their read time, since a read later than #3001's failure ends it, and #3003
// last.
func TestALaterReadEndsAFailedRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const recovered, neverFailed, failing = 3001, 3002, 3003
	checked := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Microsecond)
	for _, number := range []int{recovered, failing} {
		storeStaleHeadRow(t, ctx, pool, issue, staleHeadRow{repo: "acme/widgets", state: "merged", number: number, checkedAt: &checked})
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		writeServerError(w)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.log = silentLog
	start := time.Now().UTC().Truncate(time.Microsecond)
	if err := reconcile.reconcilePullRequestHeads(ctx, start); err != nil {
		t.Fatalf("the head pass: %v", err)
	}
	if failedAt, _ := readFailedAt(t, ctx, pool, "acme/widgets", recovered); failedAt == nil || !failedAt.Equal(start) {
		t.Fatalf("premise: #%d failed its read at %v; want the pass's moment %s", recovered, failedAt, start)
	}
	later := start.Add(5 * time.Minute)
	if _, err := pool.Exec(ctx, releaseBeforeStamp, "acme/widgets", recovered, later, releaseBeforeRule); err != nil {
		t.Fatalf("the release before stamps #%d read: %v", recovered, err)
	}
	stampedAfter := later.Add(time.Minute)
	storeStaleHeadRow(t, ctx, pool, issue, staleHeadRow{repo: "acme/widgets", state: "merged", number: neverFailed, checkedAt: &stampedAfter})
	heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the heads: %v", err)
	}
	if got, want := listedNumbers(heads), []int{recovered, neverFailed, failing}; !slices.Equal(got, want) {
		t.Errorf("the rule arm lists %v; want %v: a read later than a failure ends it, and the row whose read failed last comes last", got, want)
	}
}

// TestOnlyAWriteThatStartsTheReadsAnewClearsAFailedRead: a row of the head pass's rule arm fails its
// read with a 500, and then one write of this build reaches it. A mark that leaves it unread, on a
// link's change or on a push of its merge, an event that moves its head, and a read that completes
// and stamps it start its reads anew and clear the failure. A read that leaves it unread, as one
// whose history GitHub did not answer does, and an event no newer than the row lay no new read
// time and keep it. The head pass then lists the row ahead of a row whose read failed a minute
// before it, where the failure was cleared, and after that row where it was kept.
func TestOnlyAWriteThatStartsTheReadsAnewClearsAFailedRead(t *testing.T) {
	t.Parallel()
	const number, failedEarlier = 4002, 4001
	url := fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)
	upsert := func(t *testing.T, ctx context.Context, pool *store.Pool, head string, eventAt time.Time, checkedAt *time.Time, fromEvent bool) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: "fix", BaseRef: "main", State: "open",
			AttributionSource: "commit_message", Title: "Tidy the popup", URL: url, EventAt: &eventAt, CheckedAt: checkedAt, FromEvent: fromEvent,
		}); err != nil {
			t.Fatal(err)
		}
	}
	sameHead := fmt.Sprintf("%040x", number)
	storedEvent := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		write           func(t *testing.T, ctx context.Context, pool *store.Pool, at time.Time)
		cleared, unread bool
		want            []int
	}{
		{"a link's change leaves it unread", func(t *testing.T, ctx context.Context, pool *store.Pool, _ time.Time) {
			if err := (&Attributor{}).LeaveLinkedHeadsUnread(ctx, pool, []string{url}); err != nil {
				t.Fatal(err)
			}
		}, true, true, []int{number, failedEarlier}},
		{"a push of its merge leaves it unread", func(t *testing.T, ctx context.Context, pool *store.Pool, _ time.Time) {
			if left, err := (&Attributor{}).LeaveClosedHeadsUnread(ctx, pool, "acme/widgets", "main", fmt.Sprintf("%040x", 0xb000),
				fmt.Sprintf("Merge pull request #%d from acme/fix", number)); err != nil || left != 1 {
				t.Fatalf("leave #%d unread on a push of its merge: %d rows, %v; want 1", number, left, err)
			}
		}, true, true, []int{number, failedEarlier}},
		{"an event moves its head", func(t *testing.T, ctx context.Context, pool *store.Pool, at time.Time) {
			upsert(t, ctx, pool, fmt.Sprintf("%040x", 0xc000+number), at, nil, true)
		}, true, true, []int{number, failedEarlier}},
		{"a read that completes stamps it", func(t *testing.T, ctx context.Context, pool *store.Pool, at time.Time) {
			upsert(t, ctx, pool, sameHead, at, &at, false)
		}, true, false, []int{failedEarlier}},
		{"a read whose history goes unanswered leaves it unread", func(t *testing.T, ctx context.Context, pool *store.Pool, at time.Time) {
			upsert(t, ctx, pool, sameHead, at, nil, false)
		}, false, true, []int{failedEarlier, number}},
		{"an event no newer than the row", func(t *testing.T, ctx context.Context, pool *store.Pool, _ time.Time) {
			upsert(t, ctx, pool, sameHead, storedEvent, nil, true)
		}, false, false, []int{failedEarlier, number}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			checked := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Microsecond)
			storeStaleHeadRow(t, ctx, pool, issue, staleHeadRow{repo: "acme/widgets", state: "open", number: number, checkedAt: &checked})
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
				writeServerError(w)
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			reconcile.log = silentLog
			failed := time.Now().UTC().Truncate(time.Microsecond)
			if err := reconcile.reconcilePullRequestHeads(ctx, failed); err != nil {
				t.Fatalf("the head pass: %v", err)
			}
			if failedAt, _ := readFailedAt(t, ctx, pool, "acme/widgets", number); failedAt == nil || !failedAt.Equal(failed) {
				t.Fatalf("premise: #%d failed its read at %v; want the pass's moment %s", number, failedAt, failed)
			}
			tc.write(t, ctx, pool, failed.Add(5*time.Minute))
			failedAt, checkedAt := readFailedAt(t, ctx, pool, "acme/widgets", number)
			if (checkedAt == nil) != tc.unread {
				t.Errorf("premise: #%d after the write is read at %v; want it unread %v", number, checkedAt, tc.unread)
			}
			if tc.cleared && failedAt != nil {
				t.Errorf("#%d after the write failed its read at %v; want no failure: the write started its reads anew", number, failedAt)
			}
			if !tc.cleared && (failedAt == nil || !failedAt.Equal(failed)) {
				t.Errorf("#%d after the write failed its read at %v; want the failure at %s kept: the write read nothing new", number, failedAt, failed)
			}
			storeStaleHeadRow(t, ctx, pool, issue, staleHeadRow{repo: "acme/widgets", state: "open", number: failedEarlier})
			if _, err := pool.Exec(ctx, `update pull_request_heads set read_failed_at = $3 where repo = $1 and number = $2`,
				"acme/widgets", failedEarlier, failed.Add(-time.Minute)); err != nil {
				t.Fatalf("store the failed read of #%d: %v", failedEarlier, err)
			}
			heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
			if err != nil {
				t.Fatalf("list the heads: %v", err)
			}
			if got := listedNumbers(heads); !slices.Equal(got, tc.want) {
				t.Errorf("the head pass lists %v; want %v", got, tc.want)
			}
		})
	}
}
