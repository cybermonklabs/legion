package delivery

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var pullNumberInPath = regexp.MustCompile(`/pulls/([0-9]+)`)

// TestARuleRaiseStampsASameRepositoryHeadFromItsStoredInputs shows that the head pass stamps a
// row of the rule before headRepositoryRule from its stored inputs and verified pull request
// identity without calling GitHub. Controls include a parent's pull request keyed under the fork,
// a head in another repository, stale or absent inputs, and a row with no verified pull request ID.
func TestARuleRaiseStampsASameRepositoryHeadFromItsStoredInputs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 96)
	const (
		settles    = 901
		forkKeyed  = 902
		forkHeaded = 903
		stale      = 904
		noInputs   = 905
		noIdentity = 906
		repoID     = int64(7001)
	)
	numbers := []int{settles, forkKeyed, forkHeaded, stale, noInputs, noIdentity}
	at := time.Now().Add(-time.Hour)
	for _, number := range numbers {
		head := attributedHeadRow(number, &issue, sourceTitleBody)
		head.State, head.MergedAt, head.EventAt, head.CheckedAt = "merged", &at, &at, &at
		head.MergeCommitSHA = fmt.Sprintf("%040x", number)
		head.PullRepositoryID = repoID
		if number == noIdentity {
			head.PullRepositoryID, head.PullRequestID = 0, 0
		}
		if number == forkKeyed {
			head.URL = parentURL(number)
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store merged head #%d: %v", number, err)
		}
		if number == noInputs {
			continue
		}
		headRepo := "acme/widgets"
		if number == forkHeaded {
			headRepo = "other/widgets"
		}
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: number, Title: head.Title, URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
			Author: "octocat", CreatedAt: &at, MergedAt: &at, Attribution: ownHead(headRepo, AttributionInputs{}),
		}); err != nil {
			t.Fatalf("store the inputs of #%d: %v", number, err)
		}
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $2 where repo = 'acme/widgets' and number = any($1)`,
		numbers, headRepositoryRule-1); err != nil {
		t.Fatalf("stamp the heads with rule %d: %v", headRepositoryRule-1, err)
	}
	if _, err := pool.Exec(ctx, `update delivery_pull_requests set attribution_inputs_stale = true where repo = 'acme/widgets' and number = $1`, stale); err != nil {
		t.Fatalf("make the inputs of #%d stale: %v", stale, err)
	}
	var whole []int32
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(number order by number), '{}') from delivery_pull_requests
		where repo = 'acme/widgets' and not `+attributionInputsUnread).Scan(&whole); err != nil {
		t.Fatalf("read the whole inputs: %v", err)
	}
	if fmt.Sprint(whole) != fmt.Sprint([]int{settles, forkKeyed, forkHeaded, noIdentity}) {
		t.Fatalf("the pull requests with whole stored inputs are %v, want [%d %d %d %d]: the fixture does not hold what the controls need",
			whole, settles, forkKeyed, forkHeaded, noIdentity)
	}

	var mu sync.Mutex
	asked := map[int]int{}
	fake := newFakeGitHub(t)
	for _, repo := range []string{"acme/widgets", parentRepo, "other/widgets"} {
		fake.handle("GET /repos/"+repo+"/pulls/", func(w http.ResponseWriter, r *http.Request) {
			if match := pullNumberInPath.FindStringSubmatch(r.URL.Path); match != nil {
				number, _ := strconv.Atoi(match[1])
				mu.Lock()
				asked[number]++
				mu.Unlock()
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
	}
	if err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the head pass: %v", err)
	}

	var rule int
	var headRepo *string
	var headRepoID *int64
	if err := pool.QueryRow(ctx, `select attribution_rule, head_repo, head_repo_id from pull_request_heads where repo = 'acme/widgets' and number = $1`,
		settles).Scan(&rule, &headRepo, &headRepoID); err != nil {
		t.Fatalf("read #%d: %v", settles, err)
	}
	if rule != headRepositoryRule || headRepo == nil || *headRepo != "acme/widgets" || headRepoID == nil || *headRepoID != repoID {
		t.Errorf("#%d after the pass: rule %d, head %v, id %v; want rule %d, head acme/widgets, id %d from its stored inputs",
			settles, rule, headRepo, headRepoID, headRepositoryRule, repoID)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked[settles] != 0 {
		t.Errorf("GitHub was asked %d times for #%d, want never: its stored inputs settle the rule", asked[settles], settles)
	}
	for _, number := range numbers[1:] {
		if asked[number] == 0 {
			t.Errorf("control: GitHub was never asked for #%d, want it read: its stored inputs do not settle the rule", number)
		}
	}
}

func TestRule21KeepsMainGitHubReadEligibility(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now()
	checkedAt := now.Add(-2 * ParentPullRequestReadEvery)
	parentID, forkID := testRepositoryID(parentRepo), testRepositoryID(forkRepo)
	rows := []struct {
		name, state, readVia string
		number, rule, reads int
	}{
		{name: "checked installed parent", state: "merged", number: 907, rule: 20},
		{name: "installed parent under an older rule", state: "merged", number: 908, rule: 19, reads: 1},
		{name: "checked parent through a fork", state: "merged", readVia: forkRepo, number: 909, rule: 20},
		{name: "parent through a fork under an older rule", state: "merged", readVia: forkRepo, number: 910, rule: 19, reads: 1},
		{name: "open head missing its inputs digest", state: "open", number: 911, rule: 20, reads: 1},
	}
	pulls := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		head := attributedHeadRow(row.number, nil, sourceNone)
		head.Repo, head.URL, head.State, head.ReadVia = parentRepo, parentURL(row.number), row.state, row.readVia
		head.PullRequestID, head.PullRepositoryID = testPullRequestID(parentRepo, row.number), parentID
		head.EventAt, head.CheckedAt = &checkedAt, &checkedAt
		payload := parentPullJSON(row.number, head.Title, head.HeadRef, head.HeadSHA, row.state)
		payload["updated_at"] = checkedAt.Add(time.Second).UTC().Format(time.RFC3339)
		if row.state == "merged" {
			head.MergedAt, head.MergeCommitSHA = &checkedAt, fmt.Sprintf("%040x", row.number)
			head = withReadInputs(head)
			payload["state"], payload["merged"] = "closed", true
			payload["merged_at"], payload["merge_commit_sha"] = checkedAt.UTC().Format(time.RFC3339), head.MergeCommitSHA
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store %s: %v", row.name, err)
		}
		tag, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $3,
			head_repo = $4, head_repo_id = $5, held_repository_id = $5, read_via = nullif($6, '')
			where repo = $1 and number = $2 and attribution_complete and checked_at is not null
				and pull_repository_id = $7 and pull_request_id = $8
				and (read_inputs_digest is null) = ($9 = 'open')`,
			parentRepo, row.number, row.rule, forkRepo, forkID, row.readVia, parentID, head.PullRequestID, row.state)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set the checked fork identity of %s: updated %d rows (%v), want one", row.name, tag.RowsAffected(), err)
		}
		pulls[fmt.Sprintf("%s#%d", parentRepo, row.number)] = payload
	}
	var owesMove bool
	if err := pool.QueryRow(ctx, `select exists (select from pull_request_moves_owed)
		or exists (select from pull_request_moves_retained)`).Scan(&owesMove); err != nil || owesMove {
		t.Fatalf("fixture has a queued move: %v (%v), want none", owesMove, err)
	}

	fake := newFakeGitHub(t)
	reads := &parentReads{}
	servePulls(t, fake, reads, pulls)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
		t.Fatalf("the head pass: %v", err)
	}
	if err := reconcile.ReadParentPullRequests(ctx, now); err != nil {
		t.Fatalf("the parent timer: %v", err)
	}
	for _, row := range rows {
		if got := len(reads.of(fmt.Sprintf("%s#%d", parentRepo, row.number))); got != row.reads {
			t.Errorf("%s #%d made %d pull request GETs, want %d", row.name, row.number, got, row.reads)
		}
	}
}

func TestARuleRaiseSettlesVerifiedHeadsWithoutReadingItsOverflow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Now().Add(-time.Hour)
	const first = 2000
	const total = SettledHeadsPerPass + 3
	for index := range total {
		number := first + index
		head := attributedHeadRow(number, nil, sourceNone)
		head.EventAt, head.CheckedAt = &at, &at
		switch index {
		case 0:
			head.VerifiedHeadRepository = head.Repo
			head = withReadInputs(head)
		case 1:
			head.HeadRepo, head.HeadRepoID = head.Repo, head.PullRepositoryID
			head = withReadInputs(head)
		default:
			head.State, head.MergedAt = "merged", &at
			head.MergeCommitSHA = fmt.Sprintf("%040x", number)
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store head #%d: %v", number, err)
		}
		if index >= 2 {
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: head.Repo, Number: number, Title: head.Title, URL: head.URL,
				Author: "octocat", CreatedAt: &at, MergedAt: &at,
				Attribution: ownHead(head.Repo, AttributionInputs{}),
			}); err != nil {
				t.Fatalf("store old inputs for #%d: %v", number, err)
			}
		}
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $2
		where repo = 'acme/widgets' and number >= $1`, first, headRepositoryRule-1); err != nil {
		t.Fatalf("set the previous rule: %v", err)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the rule raise asked GitHub for #%s, which the database can settle", r.PathValue("number"))
		w.WriteHeader(http.StatusNotFound)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	for pass, wantOld := range []int{total - SettledHeadsPerPass, 0} {
		if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
			t.Fatalf("head pass %d: %v", pass+1, err)
		}
		var old, openRule int
		if err := pool.QueryRow(ctx, `select count(*) filter (where attribution_rule < $2),
			max(attribution_rule) filter (where number = $1)
			from pull_request_heads where repo = 'acme/widgets' and number >= $1`,
			first, headRepositoryRule).Scan(&old, &openRule); err != nil {
			t.Fatalf("read the rules after pass %d: %v", pass+1, err)
		}
		if old != wantOld || openRule != headRepositoryRule {
			t.Errorf("after pass %d: %d old rows and open rule %d, want %d old rows and open rule %d",
				pass+1, old, openRule, wantOld, headRepositoryRule)
		}
	}
}

func TestRuleSettlementDoesNotOverwriteANewerMergeDecision(t *testing.T) {
	t.Parallel()
	r := newCreditedPullRig(t, "merged", &creditedIssue, creditedIssue+": the work", false)
	at, err := time.Parse(time.RFC3339, r.updated)
	if err != nil {
		t.Fatal(err)
	}
	const uncontested = creditedPull + 1
	control := attributedHeadRow(uncontested, nil, sourceNone)
	control.State, control.EventAt, control.CheckedAt, control.MergedAt = "merged", &at, &at, &at
	control.MergeCommitSHA = fmt.Sprintf("%040x", uncontested)
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, control); err != nil {
		t.Fatal(err)
	}
	r.exec(`
		update pull_request_heads
		set attribution_rule = $3, pull_repository_id = $4, pull_request_id = $4::bigint * 10000 + number,
			head_repo = repo, head_repo_id = $4
		where repo = $1 and number in ($2, $5)
	`, r.repo, creditedPull, headRepositoryRule-1, creditedRepository, uncontested)

	type settlement struct {
		count int64
		err   error
	}
	done := make(chan settlement, 1)
	ctx := r.ctx
	var started bool
	r.ctx = store.WithBeforeCommit(ctx, func(_ context.Context, tx pgx.Tx) error {
		var rule int
		var issue *string
		if err := tx.QueryRow(ctx, `
			select attribution_rule, issue_key from pull_request_heads where repo = $1 and number = $2
		`, r.repo, creditedPull).Scan(&rule, &issue); err != nil {
			return err
		}
		if rule != attributionRuleUnidentified || !sameText(issue, &creditedIssue) {
			return fmt.Errorf("the merge writer has rule %d and credit %q before commit, want rule 0 and credit %q",
				rule, creditedTo(issue), creditedIssue)
		}
		started = true
		go func() {
			count, err := settleSameRepositoryHeads(ctx, r.pool)
			done <- settlement{count: count, err: err}
		}()
		return testwait.Until(t, "settlement to finish or wait behind the merge writer's row lock", func() (error, bool) {
			if len(done) != 0 {
				return nil, true
			}
			waiters, err := storetest.LockWaiters(ctx, tx)
			return err, err != nil || waiters > 0
		})
	})
	r.event(at.Add(time.Second).Format(time.RFC3339), map[string]string{
		"head_sha": "7171717171717171717171717171717171717171", "title": creditedIssue + ": the work",
		"url": "https://github.com/" + r.repo + "/pull/772", "state": "closed", "merged": "true",
		"merged_at": r.updated, "merge_commit_sha": "7272727272727272727272727272727272727272",
	})
	if !started {
		t.Fatal("the merge writer did not reach its commit hook")
	}
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	head := readHead(t, ctx, r.pool, r.repo, creditedPull)
	if head.attributionRule != attributionRuleUnidentified || !sameText(head.IssueKey, &creditedIssue) {
		t.Errorf("settlement left the newer decision with rule %d and credit %q, want rule 0 and credit %q",
			head.attributionRule, creditedTo(head.IssueKey), creditedIssue)
	}
	if control := readHead(t, ctx, r.pool, r.repo, uncontested); got.count != 1 || control.attributionRule != headRepositoryRule {
		t.Errorf("settled %d rows and left the unlocked row at rule %d, want 1 row at rule %d",
			got.count, control.attributionRule, headRepositoryRule)
	}
}

// ruleRaiseRig is open pull requests of acme/widgets stored under the rule before this one, whose
// pages (the pull request, five pages of its commits and the comparison of its base and head)
// GitHub answers 502 failures times in a pass before it answers each. It counts every request of
// a page, retries included, and the reconcile waits between the tries on a fake clock.
type ruleRaiseRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	fake      *fakeGitHub
	reconcile *Reconcile
	waits     *clocktest.Fake
	numbers   []int
	failures  int

	mu     sync.Mutex
	sent   int
	failed int
	tries  map[string]int
}

func newRuleRaiseRig(t *testing.T, rows, failures int) *ruleRaiseRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedDeliveryProject(t, ctx, pool)
	repositoryID := testRepositoryID("acme/widgets")
	rig := &ruleRaiseRig{t: t, ctx: ctx, pool: pool, fake: newFakeGitHub(t), failures: failures, tries: map[string]int{}}
	at := time.Now().Add(-time.Hour)
	for index := range rows {
		number := 911 + index
		rig.numbers = append(rig.numbers, number)
		head := attributedHeadRow(number, nil, sourceNone)
		head.HeadRef, head.Title = fmt.Sprintf("tidy/%d", number), "Tidy the popup"
		head.EventAt, head.CheckedAt = &at, &at
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store open head #%d: %v", number, err)
		}
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $2 where repo = 'acme/widgets' and number = any($1)`,
		rig.numbers, AttributionRuleVersion-1); err != nil {
		t.Fatalf("stamp the heads with rule %d: %v", AttributionRuleVersion-1, err)
	}
	rig.fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		if !rig.answers(w, r) {
			return
		}
		number, _ := strconv.Atoi(r.PathValue("number"))
		mustEncode(t, w, map[string]any{
			"id":     testPullRequestID("acme/widgets", number),
			"number": number, "title": "Tidy the popup", "body": "", "html_url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
			"state": "open", "merged": false, "updated_at": time.Now().UTC().Format(time.RFC3339),
			"head": map[string]any{"ref": fmt.Sprintf("tidy/%d", number), "sha": "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a",
				"repo": map[string]any{"full_name": "acme/widgets", "id": repositoryID}},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/widgets", "id": repositoryID}},
		})
	})
	rig.fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		if !rig.answers(w, r) {
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 0 {
			page = 1
		}
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s://%s%s?per_page=100&page=%d>; rel="next"`, scheme, r.Host, r.URL.Path, page+1))
		mustEncode(t, w, []any{map[string]any{"sha": fmt.Sprintf("%040d", page), "commit": map[string]any{"message": "Tidy the popup"}}})
	})
	rig.fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		if !rig.answers(w, r) {
			return
		}
		mustEncode(t, w, map[string]any{"total_commits": 1, "commits": []any{
			map[string]any{"sha": "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a", "commit": map[string]any{"message": "Tidy the popup"}},
		}})
	})
	rig.reconcile = NewReconcile(pool, rig.fake.newTestClient(), events.NewBroker(), NewAttributor())
	rig.waits = clocktest.New(time.Now())
	rig.reconcile.clock = rig.waits
	return rig
}

// answers counts the request r of a page and answers it 502 unless this pass has sent its URL
// failures times since the URL's last answer; it reports whether the caller answers the page.
func (rig *ruleRaiseRig) answers(w http.ResponseWriter, r *http.Request) bool {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.sent++
	url := r.URL.Path + "?" + r.URL.RawQuery
	rig.tries[url]++
	if rig.tries[url]%(rig.failures+1) != 0 {
		rig.failed++
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"message":"Server Error"}`)
		return false
	}
	return true
}

// pass runs one pass of the reconcile past its retry waits and answers the page requests it sent.
func (rig *ruleRaiseRig) pass(run func()) int {
	rig.t.Helper()
	rig.mu.Lock()
	before := rig.sent
	clear(rig.tries)
	rig.mu.Unlock()
	movePastPageRetries(rig.t, rig.waits, run)
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.sent - before
}

func (rig *ruleRaiseRig) headPass() int {
	rig.t.Helper()
	var err error
	sent := rig.pass(func() { err = rig.reconcile.reconcilePullRequestHeads(rig.ctx, time.Now()) })
	if err != nil {
		rig.t.Fatalf("the head pass: %v", err)
	}
	return sent
}

func (rig *ruleRaiseRig) underOldRule() int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = any($1) and attribution_rule < $2`,
		rig.numbers, AttributionRuleVersion).Scan(&n); err != nil {
		rig.t.Fatalf("count the rows under the old rule: %v", err)
	}
	return n
}

func (rig *ruleRaiseRig) leftUnread() int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = any($1) and checked_at is null`,
		rig.numbers).Scan(&n); err != nil {
		rig.t.Fatalf("count the rows left unread: %v", err)
	}
	return n
}

const ruleRaiseRows = 9

// TestARuleRaiseReadsAtMostItsCallBudgetAPass shows that the head pass reads the rows a raised
// rule offers under RuleRaiseCallsPerPass GitHub requests: nine rows of seven pages each (the pull
// request, five pages of its commits and the comparison of its base and head) cost more than one
// pass's budget, so one pass sends at most the budget and leaves a row under its old rule, which a
// later pass reads. Every try of a page is a request: where GitHub answers each page 502 twice
// before its answer, a row sends 21 requests, and the request past the budget is not sent; the row
// it falls in waits under its old rule for the next pass, never left unread, and each pass reads
// at least one row.
// Mutant: M-RetryUncharged, M-RuleRaiseConcurrent, M-SpentReadLeavesRowUnread.
func TestARuleRaiseReadsAtMostItsCallBudgetAPass(t *testing.T) {
	t.Parallel()
	t.Run("pages answered at the first try", func(t *testing.T) {
		t.Parallel()
		rig := newRuleRaiseRig(t, ruleRaiseRows, 0)
		firstPass := rig.headPass()
		leftAfterFirst := rig.underOldRule()
		secondPass := rig.headPass()
		if left := rig.underOldRule(); left != 0 {
			t.Fatalf("%d of the %d rows are under the old rule after two passes, want none: the second pass reads what the first left", left, ruleRaiseRows)
		}
		perRow := (firstPass + secondPass) / ruleRaiseRows
		if perRow*ruleRaiseRows <= RuleRaiseCallsPerPass {
			t.Fatalf("a row cost %d calls, %d for the %d rows, want more than one pass's budget of %d: the fixture cannot show the bound",
				perRow, perRow*ruleRaiseRows, ruleRaiseRows, RuleRaiseCallsPerPass)
		}
		if firstPass > RuleRaiseCallsPerPass {
			t.Errorf("the first pass made %d GitHub calls, want at most %d", firstPass, RuleRaiseCallsPerPass)
		}
		if leftAfterFirst == 0 {
			t.Errorf("the first pass read all %d rows at %d calls each, want some left under the old rule for the next pass", ruleRaiseRows, perRow)
		}
	})
	t.Run("pages answered 502 twice before each answer", func(t *testing.T) {
		t.Parallel()
		rig := newRuleRaiseRig(t, ruleRaiseRows, 2)
		total := 0
		for pass := 1; ; pass++ {
			sent := rig.headPass()
			total += sent
			if sent > RuleRaiseCallsPerPass {
				t.Errorf("pass %d sent %d GitHub requests, retries included, want at most %d: request %d waits for the next pass",
					pass, sent, RuleRaiseCallsPerPass, RuleRaiseCallsPerPass+1)
			}
			if unread := rig.leftUnread(); unread != 0 {
				t.Errorf("after pass %d, %d rows are left unread, want none: a row the budget cuts off waits under its old rule, unwritten", pass, unread)
			}
			left := rig.underOldRule()
			if pass == 1 {
				if left == ruleRaiseRows {
					t.Fatalf("control: the first pass read none of the %d rows, want it to read what its budget holds", ruleRaiseRows)
				}
				if left == 0 {
					t.Errorf("the first pass read all %d rows, want some left under the old rule for the next pass", ruleRaiseRows)
				}
			}
			if left == 0 {
				break
			}
			if pass == ruleRaiseRows {
				t.Fatalf("%d rows are under the old rule after %d passes, want none: each pass reads at least one row", left, pass)
			}
		}
		rig.mu.Lock()
		failed := rig.failed
		rig.mu.Unlock()
		if failed == 0 || total <= RuleRaiseCallsPerPass {
			t.Fatalf("control: the fake answered %d requests 502 of %d in all, want some, and more requests than one pass's budget of %d",
				failed, total, RuleRaiseCallsPerPass)
		}
	})
}

// TestTheMovesOfInstalledParentsShareTheRuleRaisesCallBudget shows that one reconcile pass reads
// the rule half and guards the move of each row keyed under a fork whose parent the App is
// installed on under one budget of RuleRaiseCallsPerPass GitHub requests, retries included. Two
// rows of the rule before this one and fifteen such rows, every page answered 502 twice before its
// answer, cost 90 requests, so the first pass moves what the rule half leaves room for and a later
// pass moves the rest. Control: the first pass moves a row, and every row is moved and read.
// Mutant: M-MoveUnmetered, M-MoveBudgetNotShared.
func TestTheMovesOfInstalledParentsShareTheRuleRaisesCallBudget(t *testing.T) {
	t.Parallel()
	rig := newRuleRaiseRig(t, 2, 2)
	const firstMove, moves = 951, 15
	readAt := time.Now().Add(-time.Hour)
	for number := firstMove; number < firstMove+moves; number++ {
		storeForkKeyedRow(t, rig.ctx, rig.pool, number, parentURL(number), "open", "", readAt)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update pull_request_heads set read_inputs_digest = 'stored' where repo = $1 and number >= $2`,
		forkRepo, firstMove); err != nil {
		t.Fatalf("store the read inputs of the rows under the fork, so the rule half offers none: %v", err)
	}
	rig.fake.handle("GET /repos/upstream/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		if !rig.answers(w, r) {
			return
		}
		number, _ := strconv.Atoi(r.PathValue("number"))
		mustEncode(t, w, parentPullJSON(number, "the work", "legion/work", fmt.Sprintf("%040x", number), "open"))
	})
	rig.fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, r *http.Request) {
		if !rig.answers(w, r) {
			return
		}
		mustEncode(t, w, map[string]any{"full_name": forkRepo, "fork": true, "parent": map[string]any{"full_name": parentRepo}})
	})
	keyed := func(repo string) int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads where repo = $1 and number >= $2`, repo, firstMove).Scan(&n); err != nil {
			t.Fatalf("count the rows under %s: %v", repo, err)
		}
		return n
	}
	for pass := 1; ; pass++ {
		sent := rig.pass(func() { rig.reconcile.runOnce(rig.ctx) })
		if sent > RuleRaiseCallsPerPass {
			t.Errorf("pass %d sent %d GitHub requests for the rule half and the moves' guards, retries included, want at most %d",
				pass, sent, RuleRaiseCallsPerPass)
		}
		underFork := keyed(forkRepo)
		if pass == 1 && underFork == moves {
			t.Fatalf("control: the first pass moved none of the %d rows, want it to move what the rule half left room for", moves)
		}
		if underFork == 0 && rig.underOldRule() == 0 {
			break
		}
		if pass == 5 {
			t.Fatalf("after %d passes %d rows are under the fork and %d under the old rule, want none", pass, underFork, rig.underOldRule())
		}
	}
	var held int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads where repo = $1 and number >= $2 and head_repo = $3 and read_via is null`,
		parentRepo, firstMove, forkRepo).Scan(&held); err != nil || held != moves {
		t.Fatalf("control: %d rows (%v) are under %s with head %s and no read_via, want all %d", held, err, parentRepo, forkRepo, moves)
	}
}
