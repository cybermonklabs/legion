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

func awaitReadinessQueries(fake *windowTestGitHub) func(t *testing.T, what string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	sent, count := make(chan struct{}, 1), fake.readinessQueryTime
	fake.readinessQueryTime = func(name, query string) {
		if count != nil {
			count(name, query)
		}
		select {
		case sent <- struct{}{}:
		default:
		}
	}
	return func(t *testing.T, what string) {
		t.Helper()
		select {
		case <-sent:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s was not read before the minute's edge", what)
		}
	}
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
	var tasks []workflowstore.PlanTask
	for _, number := range numbers {
		work := fmt.Sprintf("work-%d", number)
		tasks = append(tasks, workflowstore.PlanTask{ID: work, Role: "implementer"},
			workflowstore.PlanTask{ID: fmt.Sprintf("check-%d", number), Role: "reviewer", Needs: &[]string{work}})
	}
	nameReadinessTasks(t, r, tasks, numbers...)
	startReadinessReviews(t, r, numbers...)
}

func startReadinessReviews(t *testing.T, r *WindowReconcile, numbers ...int) {
	t.Helper()
	startReadinessReviewsOf(t, r, "LINK-1", numbers...)
}

func startReadinessReviewsOf(t *testing.T, r *WindowReconcile, issue string, numbers ...int) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt)
			select $3, 'default/check-' || n, 'check-' || n, gen_random_uuid() from unnest($2::integer[]) n
			on conflict (issue_key, task_key) do update set attempt = excluded.attempt
			returning issue_key, task_key, task_id, attempt
		), attempt as (
			insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			select issue_key, attempt, task_key, task_id, gen_random_uuid(), 'LINK', 'f515dcaf-6e70-4b49-91f8-fd014db0bdea', 1,
				jsonb_build_object('id', task_id, 'role', 'reviewer') from slot
			returning issue_key, id, task_id, split_part(task_id, '-', 2)::integer as number
		)
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		select issue_key, id, 1, id::text, 'task', 0, 1, 'session-' || task_id, gen_random_uuid(),
			jsonb_build_object('workspace', 'pod', 'repository', $1::text, 'pull_request', number, 'revision', 'head-' || number)
		from attempt`, readinessReadsRepo, numbers, issue); err != nil {
		t.Fatal(err)
	}
}

func stopReadinessReviews(t *testing.T, r *WindowReconcile, numbers ...int) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update workflow_run_launches set retired = true
		where issue_key = 'LINK-1' and session in (select 'session-check-' || n from unnest($1::integer[]) n)`, numbers); err != nil {
		t.Fatal(err)
	}
}

func nameReadinessTasks(t *testing.T, r *WindowReconcile, tasks []workflowstore.PlanTask, numbers ...int) {
	t.Helper()
	ctx := t.Context()
	const issue = "LINK-1"
	seedLinkIssues(t, ctx, r.pool, 1)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{readinessReadsRepo}); err != nil {
		t.Fatal(err)
	}
	for _, number := range numbers {
		seedWindowHead(t, ctx, r.pool, readinessReadsRepo, number, "main")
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
			github_readiness = github_readiness || (select coalesce(jsonb_object_agg(key, value::timestamptz - $1::interval), '{}')
				from jsonb_each_text(github_readiness) where key in ('read_at', 'conflict_read_at', 'conflict_seen_at')),
			github_readiness_fence = github_readiness_fence || (select coalesce(jsonb_object_agg(key,
					value || jsonb_build_object('at', (value->>'at')::timestamptz - $1::interval)), '{}')
				from jsonb_each(github_readiness_fence) where key in ('asked', 'wanted')) ||
				(select coalesce(jsonb_object_agg(key, value::timestamptz - $1::interval), '{}')
				from jsonb_each_text(github_readiness_fence) where key = 'event_at')`, d); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set base_moved_at = base_moved_at - $1::interval`, d); err != nil {
		t.Fatal(err)
	}
}

func readinessReadsIntake(t *testing.T, r *WindowReconcile) func(number int, base ...string) {
	t.Helper()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{readinessReadsRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	event := 0
	return func(number int, base ...string) {
		t.Helper()
		event++
		body := windowPullRequestBody("review_request_removed", number, fmt.Sprintf("head-%d", number), "2026-09-03T12:03:00Z", 1, 2, 1)
		if len(base) != 0 {
			body["pull_request"].(map[string]any)["base"].(map[string]any)["ref"] = base[0]
		}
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
			stageReadinessMember(t, r, 7)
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

// TestTheReadinessRepairReadsEachEventAtItsWake gives the repair's loop a wake for each of three events
// in one minute.
func TestTheReadinessRepairReadsEachEventAtItsWake(t *testing.T) {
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
	awaitRead := awaitReadinessQueries(fake)
	wake := make(chan struct{})
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, wake, windowReadinessRepairInterval)
	})
	clock.AwaitArmedAt(t, "the look a minute after the first one", windowTestStart.Add(windowReadinessRepairInterval))
	clock.Advance(30 * time.Second)
	wake <- struct{}{}
	clock.AwaitArmedAt(t, "the look a minute after a wake that owes nothing", clock.Now().Add(windowReadinessRepairInterval))
	if got := reads.take(); len(got) != 0 {
		t.Fatalf("two looks with nothing owed sent %v", got)
	}

	clock.Advance(2 * windowWakeGap)
	event(7)
	wake <- struct{}{}
	awaitRead(t, "the first event")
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
		awaitRead(t, fmt.Sprintf("the event of wake %d", i+2))
		clock.AwaitArmedAt(t, fmt.Sprintf("the next minute after wake %d", i+2), edge)
		if got, want := reads.take(), map[string]int{"by number": 1, "branch rules": 1}; !maps.Equal(got, want) {
			t.Errorf("the repair at wake %d of the same minute sent %v, want %v", i+2, got, want)
		}
	}
	requireTaskReadiness(t, r, "before the next minute", map[int]string{7: "YES", 8: "YES", 9: "YES"})
	clock.Set(edge)
	clock.AwaitArmedAt(t, "the look a minute later", edge.Add(windowReadinessRepairInterval))
	if got := reads.take(); len(got) != 0 {
		t.Errorf("the look at the next minute sent %v after each event was read, want nothing", got)
	}
}

// TestTheReadinessSweepReadsOnlyWhatATaskOrAStagingNames sweeps ten times as many open pull
// requests with the same three that a review or a staging waits for.
func TestTheReadinessSweepReadsOnlyWhatATaskOrAStagingNames(t *testing.T) {
	t.Parallel()
	for _, open := range []int{25, 250} {
		t.Run(fmt.Sprintf("%d_open", open), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.readinessBranchRules = []any{}
			fake.pulls = nil
			for n := 7; n < 7+open; n++ {
				seedWindowHead(t, ctx, r.pool, readinessReadsRepo, n, "main")
				fake.pulls = append(fake.pulls, namedReadinessPull(n, "base"))
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			nameReadinessPulls(t, r, 7, 8, 10)
			stopReadinessReviews(t, r, 10)
			stageReadinessMember(t, r, 9)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			requireTaskReadiness(t, r, "after the first sweep", map[int]string{7: "YES", 8: "YES"})

			reads := countWindowReads(fake)
			waiting := namedReadinessPull(7, "base")
			waiting["reviewRequests"] = map[string]any{"totalCount": 1}
			fake.setPull(waiting)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			requireTaskReadiness(t, r, "after a sweep that found a new review request", map[int]string{7: "NO", 8: "YES"})
			if got, want := reads.take(), map[string]int{"queue": 1, "by number": 1, "branch rules": 1}; !maps.Equal(got, want) {
				t.Errorf("one sweep of %d open pull requests sent %v, want %v", open, got, want)
			}

			event := readinessReadsIntake(t, r)
			event(10)
			if err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if got := reads.take(); len(got) != 0 {
				t.Errorf("an event of a pull request that nothing names sent %v, want no read", got)
			}
			requireTaskReadiness(t, r, "after that event", map[int]string{7: "NO", 8: "YES"})
			fake.setPull(namedReadinessPull(7, "base"))
			event(7)
			requireTaskReadiness(t, r, "between a named pull request's event and its read", map[int]string{7: "NO", 8: "YES"})
			if err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			requireTaskReadiness(t, r, "after the read of a named pull request's event", map[int]string{7: "YES", 8: "YES"})
			if got, want := reads.take(), map[string]int{"by number": 1, "branch rules": 1}; !maps.Equal(got, want) {
				t.Errorf("an event of a named pull request sent %v, want %v", got, want)
			}

			startReadinessReviews(t, r, 10)
			if err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			requireTaskReadiness(t, r, "after a review of another pull request starts", map[int]string{7: "YES", 8: "YES", 10: "YES"})
		})
	}
}

// TestAPullRequestNamedAgainIsReadBeforeItCounts loses the event of a change that came while no review
// and no task waited for the pull request.
func TestAPullRequestNamedAgainIsReadBeforeItCounts(t *testing.T) {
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
	requireTaskReadiness(t, r, "while its review runs", map[int]string{7: "YES", 8: "YES"})
	stopReadinessReviews(t, r, 7)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaskReadiness(t, r, "after its review ended without a report", map[int]string{7: "UNKNOWN", 8: "YES"})
	waiting := namedReadinessPull(7, "base")
	waiting["reviewRequests"] = map[string]any{"totalCount": 1}
	fake.setPull(waiting)
	startReadinessReviews(t, r, 7)
	requireTaskReadiness(t, r, "under review again, before a read", map[int]string{7: "UNKNOWN", 8: "YES"})
	if err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaskReadiness(t, r, "under review again, after the repair", map[int]string{7: "NO", 8: "YES"})
}

func stageReadinessMember(t *testing.T, r *WindowReconcile, number int) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ($1, gen_random_uuid(), gen_random_uuid(), 'base',
			jsonb_build_array(jsonb_build_object('number', $2::integer, 'head', 'head-' || $2::integer)), '[]', 'passed')`,
		readinessReadsRepo, number); err != nil {
		t.Fatal(err)
	}
}
