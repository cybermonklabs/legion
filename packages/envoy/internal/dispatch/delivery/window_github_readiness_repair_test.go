package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const readinessRepairLogMessage = "dispatch: merge window readiness repair"

const readinessRepairCanary = "readiness-repair-credential-canary"

func invalidateReadinessTest(t *testing.T, r *WindowReconcile, numbers ...int) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = any($1)`, numbers); err != nil {
		t.Fatal(err)
	}
}

func readinessOwedTest(t *testing.T, r *WindowReconcile) bool {
	t.Helper()
	var owed bool
	if err := r.pool.QueryRow(t.Context(), `select github_readiness_invalidated_at >= (github_readiness->>'read_at')::timestamptz
		from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
}

func recordsAtLevel(buffer *lockedBuffer, level string) []map[string]any {
	return slices.DeleteFunc(loggedRecords(buffer), func(record map[string]any) bool { return record["level"] != level })
}

func readinessRepairReviewPage() map[string]any {
	return map[string]any{"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "page-0"}, "nodes": []any{}}
}

func readinessTestPullOf(number int) map[string]any {
	p := readinessTestPull("MERGEABLE", "base")
	maps.Copy(p, windowTestPull(number, "main"))
	p["potentialMergeCommit"] = map[string]any{
		"oid":               fmt.Sprintf("test-merge-%d", number),
		"parents":           map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": fmt.Sprintf("head-%d", number)}}},
		"statusCheckRollup": nil,
	}
	return p
}

// TestAReadinessRepairWaitsForTheWindowsFirstRead makes #7's facts due before the window's first read
// has stored the repository's default branch, as at a start. The repair defers until the window stores
// the branch: it reads nothing from GitHub, fails nothing, asks to run again a minute later, and warns
// about the repository at most once a minute. Once the window's read has stored the branch, the next
// run covers #7.
func TestAReadinessRepairWaitsForTheWindowsFirstRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	primeReadiness(t, r)
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repositories where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	invalidateReadinessTest(t, r, 7)
	var queries atomic.Int32
	fake.mu.Lock()
	fake.readinessQueryTime = func(string, string) { queries.Add(1) }
	fake.mu.Unlock()
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	waits := func() int {
		return len(slices.DeleteFunc(recordsAtLevel(&buffer, "WARN"), func(record map[string]any) bool {
			return record["repo"] != "acme/widgets" || !strings.Contains(fmt.Sprint(record["msg"]), "waits for the window's first read")
		}))
	}

	for run, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {59 * time.Second, 1}, {time.Second, 2}} {
		clock.Advance(step.after)
		now := clock.Now()
		next, err := r.refreshGitHubReadiness(ctx)
		if err != nil || queries.Load() != 0 {
			t.Fatalf("run %d before the window's first read made %d GitHub queries and answered %v, want none and no error",
				run+1, queries.Load(), err)
		}
		if !next.Equal(now.Add(time.Minute)) {
			t.Errorf("run %d asked to run again at %v, want %v", run+1, next, now.Add(time.Minute))
		}
		if got, want := waits(), step.want; got != want {
			t.Errorf("after run %d the repair had warned %d times that acme/widgets waits, want %d: %v",
				run+1, got, want, recordsAtLevel(&buffer, "WARN"))
		}
	}
	if errs := recordsAtLevel(&buffer, "ERROR"); len(errs) != 0 {
		t.Errorf("the repair logged errors while it waited: %v", errs)
	}
	if !readinessOwedTest(t, r) {
		t.Fatal("the facts stopped being owed although the repair read nothing")
	}

	if _, err := r.pool.Exec(ctx, storetest.WindowSeed(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`)); err != nil {
		t.Fatal(err)
	}
	next, err := r.refreshGitHubReadiness(ctx)
	if err != nil || queries.Load() == 0 || readinessOwedTest(t, r) || !next.IsZero() {
		t.Fatalf("after the window's read, the repair made %d GitHub queries, answered %v, left the facts owed %t and asked to run again at %v; want a read that covers #7",
			queries.Load(), err, readinessOwedTest(t, r), next)
	}
}

// TestAReadinessRepairLogsAnIncompleteReadAtWarn runs the repair loop over reads of #7 and #8. A read
// whose answer leaves a pull request uncovered, as where the batch left it out, its check rollup
// answered another commit or a page of its reviews answered another head, is read again by a later
// run or the sweep: the loop logs that at WARN. A read that GitHub refuses (a pull request or its
// stack), or a rules, check page or review page request that fails, is a failure whether or not the
// pull request is covered: the loop logs it at ERROR and names it, and no line holds the text of
// GitHub's answer, which carries a canary in every case.
func TestAReadinessRepairLogsAnIncompleteReadAtWarn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fail  func(*windowTestGitHub)
		level string
		want  []string
	}{
		{"incomplete read", func(fake *windowTestGitHub) { fake.omitDirect = map[int]bool{7: true} }, "WARN",
			[]string{"readiness sweep incomplete: the batch did not answer #7"}},
		{"check rollup of another commit", func(fake *windowTestGitHub) {
			fake.pulls[0]["statusCheckRollup"] = readinessCheckRollup("other-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
		}, "WARN", []string{"readiness sweep incomplete: evidence of #7"}},
		{"review page of a moved head", func(fake *windowTestGitHub) {
			fake.pulls[0]["latestOpinionatedReviews"] = readinessRepairReviewPage()
			fake.pulls[0]["statusCheckRollup"] = readinessCheckRollup("other-7", "ci-ok", "COMPLETED", "SUCCESS", 10)
			fake.reviewPageHead = "head-moved"
		}, "WARN", []string{`readiness sweep incomplete: #7: the read of page 2 of its reviews failed: GitHub answered reviews at head "head-moved"`}},
		{"refused read beside an incomplete one", func(fake *windowTestGitHub) {
			fake.omitDirect, fake.nodeRefused, fake.refuseInternal = map[int]bool{7: true}, map[int]string{8: "."}, true
		}, "ERROR", []string{"readiness sweep incomplete: the batch did not answer #7",
			"acme/widgets#8 github_readiness_pull: GitHub refused the read of the pull request"}},
		{"refused stack", func(fake *windowTestGitHub) {
			fake.direct[7], fake.nodeRefused, fake.refuseInternal = fake.pulls[0], map[int]string{7: "stack"}, true
		}, "ERROR", []string{"acme/widgets#7 github_readiness_stack: GitHub refused the stack of the pull request"}},
		{"failed rules read", func(fake *windowTestGitHub) { fake.readinessRulesFail = true }, "ERROR",
			[]string{"readiness sweep incomplete: evidence of #7",
				"acme/widgets#7 github_readiness_rules: could not read the readiness rules (GitHub answered 500)"}},
		{"failed check page request", func(fake *windowTestGitHub) {
			fake.pulls[0]["statusCheckRollup"] = map[string]any{"commit": map[string]any{"oid": "head-7"}, "contexts": map[string]any{
				"totalCount": 2, "pageInfo": map[string]any{"hasNextPage": true, "endCursor": "1"}, "nodes": []any{map[string]any{
					"__typename": "CheckRun", "id": "run-1", "databaseId": 11, "name": "ci-ok", "status": "COMPLETED", "conclusion": "SUCCESS"}}}}
			fake.readinessPageRefused = true
		}, "ERROR", []string{"readiness sweep incomplete: evidence of #7",
			"acme/widgets#7 github_readiness_head_checks: could not read the readiness head checks"}},
		{"failed review page request", func(fake *windowTestGitHub) {
			fake.pulls[0]["latestOpinionatedReviews"] = readinessRepairReviewPage()
			fake.reviewsRefused, fake.refuseInternal = true, true
		}, "ERROR", []string{"acme/widgets#7 github_readiness_reviews: could not read a page of the readiness reviews"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base"), readinessTestPullOf(8)}
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
			primeReadiness(t, r)
			invalidateReadinessTest(t, r, 7, 8)
			fake.mu.Lock()
			fake.requestID = readinessRepairCanary
			tc.fail(fake)
			fake.mu.Unlock()
			var buffer lockedBuffer
			r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
			startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
				r.splitReadinessWake(ctx, leases, make(chan struct{}))
			})
			awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessRepairLease)
			lines := slices.DeleteFunc(loggedRecords(&buffer), func(record map[string]any) bool {
				return record["msg"] != readinessRepairLogMessage
			})
			if len(lines) != 1 || lines[0]["level"] != tc.level {
				t.Fatalf("the repair logged %v, want one line at %s", lines, tc.level)
			}
			for _, want := range tc.want {
				if !strings.Contains(fmt.Sprint(lines[0]["error"]), want) {
					t.Errorf("the repair's line %q does not say %q", lines[0]["error"], want)
				}
			}
			if errs := recordsAtLevel(&buffer, "ERROR"); tc.level == "WARN" && len(errs) != 0 {
				t.Errorf("an incomplete read alone logged errors: %v", errs)
			}
			for _, record := range loggedRecords(&buffer) {
				if strings.Contains(fmt.Sprint(record), readinessRepairCanary) {
					t.Errorf("a log line holds the text of GitHub's answer: %v", record)
				}
			}
		})
	}
}

// TestReadinessIncompleteOnlyLooksThroughEveryWrapAndJoin classifies the repair's joined errors: an
// error is incomplete only where each error it wraps or joins, at any depth, is incomplete.
func TestReadinessIncompleteOnlyLooksThroughEveryWrapAndJoin(t *testing.T) {
	t.Parallel()
	incomplete := fmt.Errorf("%w: evidence of #7", errReadinessIncomplete)
	hard := errors.New("window GraphQL FORBIDDEN: Resource not accessible by integration")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"incomplete", incomplete, true},
		{"wrapped incomplete", fmt.Errorf("acme/widgets: %w", incomplete), true},
		{"joined incompletes", errors.Join(incomplete, fmt.Errorf("acme/gadgets: %w", incomplete)), true},
		{"failure", hard, false},
		{"incomplete joined with a failure", errors.Join(incomplete, hard), false},
		{"wrapped join of an incomplete and a failure", fmt.Errorf("batch: %w", errors.Join(incomplete, hard)), false},
		{"wrapped join of a failure and an incomplete", fmt.Errorf("batch: %w", errors.Join(hard, incomplete)), false},
		{"failure that names the incomplete", fmt.Errorf("%w: %w", errReadinessIncomplete, hard), false},
	} {
		if got := readinessIncompleteOnly(tc.err); got != tc.want {
			t.Errorf("%s: readinessIncompleteOnly(%v) = %t, want %t", tc.name, tc.err, got, tc.want)
		}
	}
}

func readinessPullAtHead(head string) map[string]any {
	p := readinessTestPull("MERGEABLE", "base")
	p["headRefOid"] = head
	p["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}
	return p
}

// A push keeps its readiness read when a link read moves the pull request's head row in the same
// repair pass. The merge bot admits #7 only on the readiness observation at #7's head row
// (mergewindow.GitHubAdmission), and no event carries GitHub's answer. #7's readiness is read at
// head-7 while a link read of #7 stays owed (GitHub answers the link read nothing yet). A synchronize
// to head-7b makes that observation unread; the next repair pass answers the link read at head-7b,
// which moves #7's head row to head-7b, so the snapshot holds no observation at #7's head. The
// readiness repair still reads #7 and stores one at head-7b, which the snapshot takes.
//
// Fails where the head row's move ends the readiness debt: the repair reads #7 not at all, and the
// snapshot keeps no observation at head-7b, so the merge bot leaves #7 out as unread.
func TestAPushKeepsItsReadinessReadWhenALinkReadMovesTheHeadRowInThePass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	r.WithEventFeed(caughtUpFeed())
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	primeReadiness(t, r)
	// owed is readinessOwedTest where the facts were never invalidated, which it cannot scan.
	owed := func() bool {
		t.Helper()
		var owed bool
		if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_invalidated_at >= (github_readiness->>'read_at')::timestamptz, false)
			from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed
	}
	if got := readGitHubReadinessTest(t, r)["head"]; got != "head-7" || owed() {
		t.Fatalf("control: #7's readiness after the first read is at %v and owed %t, want head-7 and not owed", got, owed())
	}
	if !linkReadOwed(t, ctx, r.pool, "acme/widgets", 7) {
		t.Fatal("control: #7 owes no link read when the push comes, so no link read moves its head row in the pass after it")
	}
	fake.mu.Lock()
	fake.pulls = []map[string]any{readinessPullAtHead("head-7b")}
	fake.direct[7] = readinessPullAtHead("head-7b")
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	fake.mu.Unlock()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "delivery-push-7", "pr.7", "pull_request",
		windowPullRequestBody("synchronize", 7, "head-7b", "2026-12-31T12:00:00Z", 1, 1, 0))); err != nil {
		t.Fatalf("route #7's synchronize: %v", err)
	}
	if !owed() {
		t.Fatal("control: #7's synchronize left its readiness read")
	}
	links := windowRESTReads(fake)["acme/widgets#7"]
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass after the push: %v", err)
	}
	var head string
	if err := r.pool.QueryRow(ctx, `select head_sha from pull_request_heads where lower(repo) = 'acme/widgets' and number = 7 and state = 'open'`).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if got := windowRESTReads(fake)["acme/widgets#7"]; got != links+1 || linkReadOwed(t, ctx, r.pool, "acme/widgets", 7) || head != "head-7b" {
		t.Fatalf("control: the pass after the push read #7's link %d times, left it owed %t and left #7's head row at %s, want one read that ends it at head-7b",
			got-links, linkReadOwed(t, ctx, r.pool, "acme/widgets", 7), head)
	}
	if p, _ := readinessSnapshotOfSeven(t, ctx, r); p.GitHubReadiness != nil {
		t.Fatalf("control: the snapshot takes #7's observation at %v though its head row moved to head-7b", readGitHubReadinessTest(t, r)["head"])
	}
	reads := readinessReadsOfSeven(fake)
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatalf("the readiness repair after the pass: %v", err)
	}
	if readinessReadsOfSeven(fake) == reads {
		t.Error("the readiness repair after the pass did not read #7, whose push made its readiness unread")
	}
	if got := readGitHubReadinessTest(t, r)["head"]; got != "head-7b" || owed() {
		t.Errorf("#7's readiness after the readiness repair is at %v and owed %t, want head-7b and not owed", got, owed())
	}
	if p, _ := readinessSnapshotOfSeven(t, ctx, r); p.GitHubReadiness == nil {
		t.Error("the snapshot after the readiness repair holds no observation at #7's head head-7b, so the merge bot leaves #7 out as unread")
	}
}
