package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const readinessReadsRepo = "acme/widgets"

type windowReads struct {
	mu   sync.Mutex
	seen map[string]int
}

func countWindowReads(fake *windowTestGitHub) *windowReads {
	reads := &windowReads{seen: map[string]int{}}
	count := func(endpoint string) {
		reads.mu.Lock()
		defer reads.mu.Unlock()
		reads.seen[endpoint]++
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.readinessQueryTime = func(_, query string) {
		switch {
		case strings.Contains(query, "mergeQueue"):
			count("queue")
		case strings.Contains(query, "pullRequests(states:OPEN"):
			count("open list")
		case strings.Contains(query, "pullRequest(number:$n0)"):
			count("by number")
		default:
			count("other query")
		}
	}
	fake.readinessRuleTime = func(string) { count("branch rules") }
	return reads
}

func (w *windowReads) take() map[string]int {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := w.seen
	w.seen = map[string]int{}
	return seen
}

func namedReadinessPull(number int, mergedOnto string) map[string]any {
	p := windowTestPull(number, "main")
	head := fmt.Sprintf("head-%d", number)
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	p["reviewDecision"], p["reviewRequests"] = nil, map[string]any{"totalCount": 0}
	p["mergeable"], p["statusCheckRollup"] = "MERGEABLE", nil
	p["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d", number), "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": mergedOnto}, map[string]any{"oid": head}}}}
	return p
}

func (g *windowTestGitHub) setPull(pull map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at := slices.IndexFunc(g.pulls, func(p map[string]any) bool { return p["number"] == pull["number"] })
	g.pulls[at] = pull
}

func nameReadinessPulls(t *testing.T, r *WindowReconcile, numbers ...int) {
	t.Helper()
	ctx := t.Context()
	const issue = "LINK-1"
	seedLinkIssues(t, ctx, r.pool, 1)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{readinessReadsRepo}); err != nil {
		t.Fatal(err)
	}
	var tasks []workflowstore.PlanTask
	for _, number := range numbers {
		seedWindowHead(t, ctx, r.pool, readinessReadsRepo, number, "main")
		tasks = append(tasks, workflowstore.PlanTask{ID: fmt.Sprintf("work-%d", number), Role: "implementer"})
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	generation, source := int64(1), workflowstore.PlanSourceDefault
	plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{ID: "f515dcaf-6e70-4b49-91f8-fd014db0bdea",
		Issue: issue, Generation: &generation, Source: &source, Tasks: tasks}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, issue, nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	for _, number := range numbers {
		if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			values ($1, $2, $3, $4)`, readinessReadsRepo, number, issue, fmt.Sprintf("default/work-%d", number)); err != nil {
			t.Fatal(err)
		}
	}
	tag, err := tx.Exec(ctx, `update pull_request_heads set issue_key = $3, attribution_complete = true, event_at = now(),
			verified_repository_head_sha = head_sha, verified_head_repository = repo, verified_repository_event_at = now()
		where repo = $1 and number = any($2)`, readinessReadsRepo, numbers, issue)
	if err != nil || tag.RowsAffected() != int64(len(numbers)) {
		t.Fatalf("name the pull requests %v: %d rows, %v", numbers, tag.RowsAffected(), err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func requireTaskReadiness(t *testing.T, r *WindowReconcile, when string, want map[int]string) {
	t.Helper()
	snapshot, err := workflowstore.ReadTaskWorkflow(t.Context(), r.pool, "LINK-1")
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	for number := range want {
		if pull := snapshot.Pull(readinessReadsRepo, number); pull != nil && pull.GitHubReadiness != nil {
			got[number] = pull.GitHubReadiness.State
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the readiness that the tasks read = %v, want %v", when, got, want)
	}
}

func passReadinessTime(t *testing.T, r *WindowReconcile, d time.Duration) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set
			github_readiness_invalidated_at = github_readiness_invalidated_at - $1::interval,
			readiness_retry_at = readiness_retry_at - $1::interval,
			github_readiness = case when github_readiness ? 'read_at' then jsonb_set(github_readiness, '{read_at}',
				to_jsonb((github_readiness->>'read_at')::timestamptz - $1::interval)) else github_readiness end`, d); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set base_moved_at = base_moved_at - $1::interval`, d); err != nil {
		t.Fatal(err)
	}
}

func readinessReadsIntake(t *testing.T, r *WindowReconcile) func(number int) {
	t.Helper()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{readinessReadsRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	event := 0
	return func(number int) {
		t.Helper()
		event++
		body := windowPullRequestBody("review_request_removed", number, fmt.Sprintf("head-%d", number), "2026-09-03T12:03:00Z", 1, 2, 1)
		delivery := windowBodyEnvelope(t, fmt.Sprintf("event-%d", event), fmt.Sprintf("pr.%d", number), "pull_request", body)
		if _, err := in.route(t.Context(), nil, delivery); err != nil {
			t.Fatal(err)
		}
	}
}

func (g *windowTestGitHub) takeReadsOf(number int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := g.initialReads[number]
	delete(g.initialReads, number)
	return reads
}

// TestAnIncompleteReadinessWaitsLongerAfterEachRepair holds the hour's reads of a pull request that
// GitHub does not answer completely, and that an event ends its wait. The other open pull requests
// are complete, so their number changes no count.
func TestAnIncompleteReadinessWaitsLongerAfterEachRepair(t *testing.T) {
	t.Parallel()
	for _, open := range []int{2, 20} {
		t.Run(fmt.Sprintf("%d_open", open), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.readinessBranchRules = []any{}
			fake.pulls = nil
			for n := 7; n < 7+open; n++ {
				fake.pulls = append(fake.pulls, namedReadinessPull(n, "base"))
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			nameReadinessPulls(t, r, 7, 8)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			requireTaskReadiness(t, r, "after the sweep", map[int]string{7: "YES", 8: "YES"})

			event := readinessReadsIntake(t, r)
			event(7)
			fake.setPull(namedReadinessPull(7, "earlier-base"))
			reads := countWindowReads(fake)
			fake.takeReadsOf(7)
			fake.takeReadsOf(8)
			var at []int
			for minute := range 61 {
				err := r.refreshGitHubReadiness(ctx)
				if fake.takeReadsOf(7) != 0 {
					at = append(at, minute)
				} else if err != nil {
					t.Fatalf("minute %d: a repair that read nothing failed: %v", minute, err)
				}
				requireTaskReadiness(t, r, fmt.Sprintf("minute %d, with GitHub's merge on an earlier base", minute), map[int]string{7: "UNKNOWN", 8: "YES"})
				passReadinessTime(t, r, time.Minute)
			}
			if want := []int{0, 1, 3, 7, 15, 30, 45, 60}; !slices.Equal(at, want) {
				t.Errorf("the repair read the incomplete pull request at the minutes %v, want %v", at, want)
			}
			if got, want := reads.take(), map[string]int{"by number": 8, "branch rules": 8}; !maps.Equal(got, want) {
				t.Errorf("an hour of repairs sent %v, want %v", got, want)
			}
			if other := fake.takeReadsOf(8); other != 0 {
				t.Errorf("the repair read the complete pull request %d times, want none", other)
			}

			event(8)
			if err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if own, other := fake.takeReadsOf(8), fake.takeReadsOf(7); own != 1 || other != 0 {
				t.Errorf("an event of the complete pull request led to %d reads of it and %d of the one that waits, want 1 and 0", own, other)
			}
			fake.setPull(namedReadinessPull(7, "base"))
			requireTaskReadiness(t, r, "before the waiting pull request's event", map[int]string{7: "UNKNOWN", 8: "YES"})
			event(7)
			if err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			requireTaskReadiness(t, r, "after the waiting pull request's event", map[int]string{7: "YES", 8: "YES"})
			fake.takeReadsOf(7)

			fake.setPull(namedReadinessPull(7, "earlier-base"))
			event(7)
			for minute, read := range []bool{true, true, false} {
				_ = r.refreshGitHubReadiness(ctx)
				if got := fake.takeReadsOf(7) != 0; got != read {
					t.Errorf("minute %d after a complete read and a new event: read = %t, want %t as at the first wait", minute, got, read)
				}
				passReadinessTime(t, r, time.Minute)
			}
		})
	}
}

// TestANewBaseEndsTheWaitOfALandingMember moves the default branch while a member of a landing
// staging and another pull request both wait.
func TestANewBaseEndsTheWaitOfALandingMember(t *testing.T) {
	t.Parallel()
	for _, found := range []string{"by its push", "by the next pass"} {
		t.Run(found, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.readinessBranchRules = []any{}
			fake.pulls = []map[string]any{namedReadinessPull(7, "base"), namedReadinessPull(8, "base")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			nameReadinessPulls(t, r, 7, 8)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
				values ($1, gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":7,"head":"head-7"}]', '[]', 'passed')`, readinessReadsRepo); err != nil {
				t.Fatal(err)
			}
			event := readinessReadsIntake(t, r)
			for _, number := range []int{7, 8} {
				event(number)
				fake.setPull(namedReadinessPull(number, "earlier-base"))
			}
			for range 4 {
				_ = r.refreshGitHubReadiness(ctx)
				passReadinessTime(t, r, time.Minute)
			}
			fake.takeReadsOf(7)
			fake.takeReadsOf(8)
			_ = r.refreshGitHubReadiness(ctx)
			if member, other := fake.takeReadsOf(7), fake.takeReadsOf(8); member != 0 || other != 0 {
				t.Fatalf("before the new base the repair read the member %d times and the other %d times, want both to wait", member, other)
			}

			for _, number := range []int{7, 8} {
				moved := namedReadinessPull(number, "base-2")
				moved["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
				fake.setPull(moved)
			}
			if found == "by its push" {
				push := windowBodyEnvelope(t, "new-base", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))
				in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
					windowRepos: []string{readinessReadsRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
				if _, err := in.route(ctx, nil, push); err != nil {
					t.Fatal(err)
				}
			} else {
				fake.mu.Lock()
				fake.base = "base-2"
				fake.mu.Unlock()
				if err := r.Pass(ctx); err != nil {
					t.Fatal(err)
				}
			}
			requireTaskReadiness(t, r, "after the new base", map[int]string{7: "UNKNOWN", 8: "UNKNOWN"})
			fake.takeReadsOf(7)
			fake.takeReadsOf(8)
			if err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if member, other := fake.takeReadsOf(7), fake.takeReadsOf(8); member != 1 || other != 0 {
				t.Errorf("after the new base the repair read the member %d times and the other %d times, want 1 and 0", member, other)
			}
			requireTaskReadiness(t, r, "after the repair of the member", map[int]string{7: "YES", 8: "UNKNOWN"})
		})
	}
}

// TestTheReadinessRepairReadsOnceAMinute gives the repair's loop a wake for each of three events in
// one minute.
func TestTheReadinessRepairReadsOnceAMinute(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.readinessBranchRules = []any{}
	fake.pulls = []map[string]any{namedReadinessPull(7, "base"), namedReadinessPull(8, "base"), namedReadinessPull(9, "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	nameReadinessPulls(t, r, 7, 8, 9)
	if err := r.sweepGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
	event := readinessReadsIntake(t, r)
	reads := countWindowReads(fake)
	idle := make(chan struct{}, 1)
	r.waitingReadiness = func() {
		select {
		case idle <- struct{}{}:
		default:
		}
	}
	wake := make(chan struct{})
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, wake, windowReadinessRepairInterval)
	})
	<-idle
	if got := reads.take(); len(got) != 0 {
		t.Fatalf("the repair's first look, with nothing owed, sent %v", got)
	}

	clock.Advance(2 * windowWakeGap)
	event(7)
	wake <- struct{}{}
	edge := windowTestStart.Add(windowReadinessRepairInterval)
	clock.AwaitArmedAt(t, "the next minute after the repair", edge)
	requireTaskReadiness(t, r, "after the first event's repair", map[int]string{7: "YES", 8: "YES", 9: "YES"})
	if got, want := reads.take(), map[string]int{"by number": 1, "branch rules": 1}; !maps.Equal(got, want) {
		t.Errorf("the first event's repair sent %v, want %v", got, want)
	}

	for i, number := range []int{8, 9} {
		event(number)
		clock.Advance(2 * windowWakeGap)
		wake <- struct{}{}
		clock.AwaitArmedAt(t, fmt.Sprintf("the next minute after wake %d", i+2), edge)
	}
	if got := reads.take(); len(got) != 0 {
		t.Errorf("two events later in the same minute sent %v, want no read before the next one", got)
	}
	requireTaskReadiness(t, r, "before the next minute", map[int]string{7: "YES", 8: "UNKNOWN", 9: "UNKNOWN"})
	clock.Set(edge)
	clock.AwaitArmedAt(t, "the minute after the second repair", edge.Add(windowReadinessRepairInterval))
	requireTaskReadiness(t, r, "after the next minute's repair", map[int]string{7: "YES", 8: "YES", 9: "YES"})
	if got, want := reads.take(), map[string]int{"by number": 1, "branch rules": 1}; !maps.Equal(got, want) {
		t.Errorf("the repair of the two later events sent %v, want %v", got, want)
	}
}
