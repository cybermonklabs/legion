package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type readinessSetIssue struct {
	r      *WindowReconcile
	issue  string
	number int
}

func (i readinessSetIssue) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := i.r.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", i.issue, err)
	}
}

func (i readinessSetIssue) place(fields map[string]any) map[string]any {
	placement := map[string]any{"workspace": "pod", "repository": "Acme/Widgets", "revision": fmt.Sprintf("head-%d", i.number)}
	for name, value := range fields {
		placement[name] = value
	}
	return placement
}

func (i readinessSetIssue) onPull() map[string]any {
	return i.place(map[string]any{"pull_request": i.number})
}

func (i readinessSetIssue) launch(t *testing.T, key, role string, placement map[string]any) {
	t.Helper()
	task := key[strings.LastIndex(key, "/")+1:]
	definition, err := json.Marshal(map[string]any{"id": task, "role": role})
	if err != nil {
		t.Fatal(err)
	}
	i.exec(t, `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt) values ($1, $2, $3, gen_random_uuid())
			on conflict (issue_key, task_key) do update set attempt = excluded.attempt
			returning issue_key, task_key, task_id, attempt
		), attempt as (
			insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			select issue_key, attempt, task_key, task_id, gen_random_uuid(), 'LINK', gen_random_uuid(), 1, $4::jsonb from slot
			returning issue_key, id
		)
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		select issue_key, id, 1, $3, 'task', 0, 1, $1 || $2, gen_random_uuid(), $5::jsonb from attempt`,
		i.issue, key, task, string(definition), placement)
}

func (i readinessSetIssue) report(t *testing.T, key, verdict, decision string, pull map[string]any) {
	t.Helper()
	i.exec(t, `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, result_pull_request)
		select issue_key, attempt, 1, 'done', $3, 'head-' || $4::integer, '{}', $5, $6::jsonb
		from workflow_task_slots where issue_key = $1 and task_key = $2`, i.issue, key, verdict, i.number, decision, pull)
}

func (i readinessSetIssue) reviewed(t *testing.T, verdict, decision string) {
	t.Helper()
	i.launch(t, "default/check", "reviewer", i.onPull())
	i.report(t, "default/check", verdict, decision, nil)
}

func (i readinessSetIssue) slot(t *testing.T, key string) {
	t.Helper()
	i.exec(t, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, i.issue, key)
}

func (i readinessSetIssue) drop(t *testing.T, key string) {
	t.Helper()
	i.exec(t, `update workflow_task_slots set cancelled = true where issue_key = $1 and task_key = $2`, i.issue, key)
}

func (i readinessSetIssue) plan(t *testing.T, tasks ...workflowstore.PlanTask) {
	t.Helper()
	ctx := t.Context()
	tx, err := i.r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	generation, source := int64(1), workflowstore.PlanSourceDefault
	plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{ID: fmt.Sprintf("f515dcaf-6e70-4b49-91f8-%012d", i.number),
		Issue: i.issue, Generation: &generation, Source: &source, Tasks: tasks}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, i.issue, nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func (i readinessSetIssue) planNext(t *testing.T) {
	t.Helper()
	i.plan(t, workflowstore.PlanTask{ID: "check", Role: "reviewer"},
		workflowstore.PlanTask{ID: "next", Role: "implementer", Needs: &[]string{"check"}})
	i.exec(t, `update workflow_task_slots set cancelled = true where issue_key = $1 and task_key like 'generated/%'`, i.issue)
}

// TestTheReadinessSweepFollowsEachWayToNameAPullRequest gives each pull request an issue of its own.
func TestTheReadinessSweepFollowsEachWayToNameAPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const merger, retro = "generated/merger/default/work", "generated/retro/default/work"
	ways := []struct {
		way  string
		read bool
		seed func(t *testing.T, i readinessSetIssue)
	}{
		{"a review that runs on it", true, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
		}},
		{"a review that runs on work that reported it", true, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/work", "implementer", i.place(nil))
			i.report(t, "default/work", "", "pass", map[string]any{"repository": "acme/widgets", "number": i.number})
			i.launch(t, "default/check", "reviewer", i.place(nil))
			i.exec(t, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
				select c.issue_key, c.attempt, w.attempt, true from workflow_task_slots c join workflow_task_slots w using (issue_key)
				where c.issue_key = $1 and c.task_key = 'default/check' and w.task_key = 'default/work'`, i.issue)
		}},
		{"a review that runs on its repository's former name", true, func(t *testing.T, i readinessSetIssue) {
			seedReadHead(t, ctx, i.r.pool, "acme/widgets-legacy", i.number, "open", i.issue)
			i.exec(t, `update pull_request_heads set pull_repository_id = 300, pull_request_id = 900 + number where number = $1`, i.number)
			i.launch(t, "default/check", "reviewer", i.place(map[string]any{"repository": "Acme/Widgets-Legacy", "pull_request": i.number}))
		}},
		{"a staging that lands", true, func(t *testing.T, i readinessSetIssue) { stageReadinessMember(t, i.r, i.number) }},
		{"a passed review, for a merger that has not started", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			i.slot(t, merger)
		}},
		{"a passed review, for a merger that is launched again", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			i.launch(t, merger, "merger", i.onPull())
			i.exec(t, `update workflow_run_launches set retired = true where session = $1`, i.issue+merger)
		}},
		{"a merger that started", true, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, merger, "merger", i.onPull())
		}},
		{"a passed review, for a retro", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			i.slot(t, retro)
		}},
		{"a passed review, for the next task", true, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
		}},
		{"a passed review that waits for its checks", true, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "waiting")
		}},
		{"a passed review whose team released it, for a started task", true, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
			i.exec(t, `update workflow_task_slots set result_attempt = attempt, attempt = null where issue_key = $1 and task_key = 'default/check'`, i.issue)
			i.launch(t, "default/next", "implementer", i.place(nil))
		}},
		{"a passed review, for a task of another issue", true, func(t *testing.T, i readinessSetIssue) {
			i.reviewed(t, "pass", "pass")
			other := readinessSetIssue{i.r, "LINK-1", 1}
			other.plan(t, workflowstore.PlanTask{ID: "next", Role: "implementer",
				QualifiedNeeds: []workflowstore.TaskNeed{{Reference: i.issue + "/check", Issue: i.issue, TaskKey: "default/check"}}})
		}},
		{"only the work that made it", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/work", "implementer", i.onPull())
			i.report(t, "default/work", "", "pass", map[string]any{"repository": "acme/widgets", "number": i.number})
			i.exec(t, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/widgets', $2, $1, 'default/work')`, i.issue, i.number)
		}},
		{"a failed review", false, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "fail", "fail")
		}},
		{"a passed review whose next task reported", false, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
			i.launch(t, "default/next", "implementer", i.place(nil))
			i.report(t, "default/next", "", "pass", nil)
		}},
		{"a passed review whose next task the plan dropped", false, func(t *testing.T, i readinessSetIssue) {
			i.planNext(t)
			i.reviewed(t, "pass", "pass")
			i.drop(t, "default/next")
		}},
		{"a review that ended without a report", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
			i.exec(t, `update workflow_run_launches set retired = true where issue_key = $1`, i.issue)
		}},
		{"a review that the plan dropped", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
			i.drop(t, "default/check")
		}},
		{"a review of a closed issue", false, func(t *testing.T, i readinessSetIssue) {
			i.launch(t, "default/check", "reviewer", i.onPull())
			i.exec(t, `update issues set status = 'done', closed_at = now() where key = $1`, i.issue)
		}},
		{"nothing", false, func(*testing.T, readinessSetIssue) {}},
	}
	const first = 10
	r, fake := newReadinessTestReconcile(t)
	fake.readinessBranchRules, fake.pulls = []any{}, nil
	seedLinkIssues(t, ctx, r.pool, first+len(ways))
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{readinessReadsRepo}); err != nil {
		t.Fatal(err)
	}
	for n := range ways {
		seedWindowHead(t, ctx, r.pool, readinessReadsRepo, first+n, "main")
		fake.pulls = append(fake.pulls, namedReadinessPull(first+n, "base"))
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	for n, way := range ways {
		way.seed(t, readinessSetIssue{r, fmt.Sprintf("LINK-%d", first+n), first + n})
		fake.takeReadsOf(first + n)
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	for n, way := range ways {
		if got := fake.takeReadsOf(first+n) != 0; got != way.read {
			t.Errorf("named by %s: read=%t, want %t", way.way, got, way.read)
		}
	}
}

// TestASweepTakesFiveThousandInTurn sweeps the pull requests of the largest load, each asked before
// at a time of its own, until each had its turn. GitHub answers as slowly as it was measured. No event
// says that the review request of the last one is gone.
func TestASweepTakesFiveThousandInTurn(t *testing.T) {
	t.Parallel()
	const waiting, open, atMost = 5190, 17070, 2 * time.Hour
	ctx := t.Context()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	seedOpenHeads(t, ctx, r.pool, open)
	fake.readinessBranchRules, fake.readinessRuleTime = []any{}, func(string) {}
	fake.pulls, fake.readinessPages = make([]map[string]any, 0, open), map[string]map[string]any{}
	for n := 1; n <= open; n++ {
		pull := namedReadinessPull(n, "base")
		if n%40 == 0 {
			head := fmt.Sprintf("head-%d", n)
			page := func(place int) map[string]any {
				return map[string]any{"commit": map[string]any{"oid": head}, "contexts": map[string]any{"totalCount": 2,
					"pageInfo": map[string]any{"hasNextPage": place == 1, "endCursor": fmt.Sprint(place)},
					"nodes": []any{map[string]any{"id": fmt.Sprintf("%d:%d", n, place), "__typename": "CheckRun", "databaseId": n*10 + place,
						"name": fmt.Sprintf("check-%d", place), "status": "COMPLETED", "conclusion": "SUCCESS"}}}}
			}
			pull["statusCheckRollup"], fake.readinessPages[head+":1"] = page(1), page(2)
		}
		fake.pulls = append(fake.pulls, pull)
		fake.direct[n] = pull
	}
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now())`, readinessReadsRepo); err != nil {
		t.Fatal(err)
	}
	seedReviewedReadinessPulls(t, r, reviewedReadinessPull{waiting, "main"})
	if _, err := r.pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('LINK-2', 'LINK', 2, 'the other reviews', 'todo', '{"kind":"system","id":"test"}', 'b')`); err != nil {
		t.Fatal(err)
	}
	reviewed := make([]int, 0, waiting-1)
	for n := 1; n < waiting; n++ {
		reviewed = append(reviewed, n)
	}
	startReadinessReviewsOf(t, r, "LINK-2", reviewed...)
	if _, err := r.pool.Exec(ctx, `alter table pull_request_window_facts disable trigger user`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		with slot as (insert into workflow_task_slots (issue_key, task_key, task_id) values ('LINK-2', 'default/work', 'work')),
		bound as (insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			select $1, n, 'LINK-2', 'default/work' from generate_series($2::integer + 1, $3::integer) n)
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness, github_readiness_fence)
		select $1, n, 'head-' || n, jsonb_build_object('head', 'head-' || n, 'base_ref', 'main', 'base', 'base', 'conflict', 'MERGEABLE',
				'review', 'NONE', 'conflict_read_at', at, 'read_at', at, 'open_review_requests', 1),
			jsonb_build_object('asked', jsonb_build_object('at', at, 'report', 0))
		from (select n, now() - interval '1 second' * (1 + (n * 7919) % $2::integer) as at from generate_series(1, $2::integer) n) asked
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness, github_readiness_fence = excluded.github_readiness_fence`,
		readinessReadsRepo, waiting, open); err != nil {
		t.Fatal(err)
	}
	queries, sent := 0, 0
	fake.readinessQueryTime = func(_, query string) {
		queries++
		switch {
		case strings.Contains(query, "pullRequest(number:$n0)"):
			clock.Advance(6700 * time.Millisecond)
		case strings.HasPrefix(query, "query readinessPages("):
			clock.Advance(2 * time.Second)
		default:
			clock.Advance(time.Second)
		}
	}
	next := func() bool {
		t.Helper()
		snapshot, err := workflowstore.ReadTaskWorkflow(ctx, r.pool, "LINK-1")
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Slot(fmt.Sprintf("default/next-%d", waiting)).Ready
	}
	start, sweeps, asked := clock.Now(), 0, map[int]bool{}
	var last time.Duration
	for ; len(asked) < waiting && clock.Now().Sub(start) <= atMost; sweeps++ {
		began, before := clock.Now(), len(asked)
		queries = 0
		if err := r.sweepGitHubReadiness(ctx); err != nil {
			t.Fatal(err)
		}
		if queries > windowReadinessSweepQueries || windowReadinessSweepQueries != 26 {
			t.Errorf("sweep %d sent %d queries, over 26", sweeps+1, queries)
		}
		sent += queries
		var again []int
		fake.mu.Lock()
		for number := range fake.initialReads {
			if number > waiting {
				t.Errorf("sweep %d read #%d, that no review and no staging waits for", sweeps+1, number)
			}
			if asked[number] {
				again = append(again, number)
			}
			asked[number] = true
		}
		clear(fake.initialReads)
		fake.mu.Unlock()
		if len(again) != 0 && len(asked) < waiting {
			t.Errorf("sweep %d read %d pull requests again before each other one had its turn", sweeps+1, len(again))
		}
		if len(asked) == before {
			t.Fatalf("sweep %d read no further pull request: %d of %d", sweeps+1, before, waiting)
		}
		last = clock.Now().Sub(start)
		if ready := next(); ready != asked[waiting] {
			t.Errorf("after %s the task that waits for #%d is ready=%t, and the sweep has read it=%t", last, waiting, ready, asked[waiting])
		}
		clock.Advance(max(0, windowReadinessSweepInterval-clock.Now().Sub(began)))
	}
	t.Logf("a turn of %d pull requests took %s: %d sweeps, %d queries", len(asked), last, sweeps, sent)
	if len(asked) != waiting || last > atMost {
		t.Errorf("%d of %d pull requests had their turn, the last after %s; want all within %s", len(asked), waiting, last, atMost)
	}
}

// TestAnEventAnEntryAndAReportAreReadAtTheNextWake gives the repair's loop a wake for each of them in
// one minute.
func TestAnEventAnEntryAndAReportAreReadAtTheNextWake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"}, reviewedReadinessPull{9, "main"})
	seedWindowHead(t, ctx, r.pool, readinessReadsRepo, 8, "main")
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, answerReadiness(8, "main", "base", "base", 0))
	fake.mu.Unlock()
	if _, err := r.pool.Exec(ctx, `delete from workflow_run_reports p using workflow_run_launches l
		where l.issue_key = p.issue_key and l.run_id = p.run_id and l.task = 'review-9'`); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	awaitRead := awaitReadinessQueries(fake)
	wake := make(chan struct{})
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, wake, windowReadinessRepairInterval)
	})
	edge := windowTestStart.Add(windowReadinessRepairInterval)
	clock.AwaitArmedAt(t, "the first look", edge)
	event := readinessReadsIntake(t, r)
	repaired := func(what string, number int) {
		t.Helper()
		for _, other := range []int{7, 8, 9} {
			fake.takeReadsOf(other)
		}
		clock.Advance(2 * windowWakeGap)
		wake <- struct{}{}
		awaitRead(t, what)
		clock.AwaitArmedAt(t, "the minute's edge after "+what, edge)
		for _, other := range []int{7, 8, 9} {
			if got := fake.takeReadsOf(other); got != 0 && other != number || got != 1 && other == number {
				t.Errorf("after %s the loop read #%d %d times", what, other, got)
			}
		}
	}
	event(7)
	repaired("the first event", 7)
	event(7)
	repaired("the second event", 7)

	startReadinessReviews(t, r, 8)
	if err := OweReviewedReadiness(ctx, r.pool, "LINK-1"); err != nil {
		t.Fatal(err)
	}
	repaired("the start of a review", 8)

	readinessSetIssue{r, "LINK-1", 9}.report(t, "default/review-9", "pass", "pass", nil)
	if err := OweReviewedReadiness(ctx, r.pool, "LINK-1"); err != nil {
		t.Fatal(err)
	}
	repaired("the report of a review", 9)
	requireNextTasks(t, r, "before the minute's edge", map[int]bool{7: true, 9: true})

	if err := OweReviewedReadiness(ctx, r.pool, "LINK-1"); err != nil {
		t.Fatal(err)
	}
	if marked, err := r.readinessWoken(ctx); err != nil || marked {
		t.Errorf("with nothing new to read, marked=%t, %v", marked, err)
	}
}

// TestTheOldestUnansweredEventIsReadFirst has a member of a staging that lands, two pull requests with
// events and one whose answer was incomplete wait for the same read.
func TestTheOldestUnansweredEventIsReadFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pulls := []reviewedReadinessPull{{6, "main"}, {7, "main"}, {8, "main"}, {9, "main"}}
	r, fake := newReviewedReadiness(t, pulls...)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	event := readinessReadsIntake(t, r)
	incomplete := answerReadiness(6, "main", "base", "base", 0)
	incomplete["mergeable"], incomplete["potentialMergeCommit"] = "UNKNOWN", nil
	incomplete["reviewDecision"] = "APPROVED"
	fake.setPull(incomplete)
	event(6)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = null where number = 6`); err != nil {
		t.Fatal(err)
	}
	readOwedReadiness(t, r)
	passReadinessTime(t, r, 2*time.Minute)
	order := func(when, query string, want ...int) {
		t.Helper()
		members, err := r.collectReadinessMembers(ctx, query, readinessReadsRepo, nil, windowReadinessRepairReads)
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, member := range members {
			got = append(got, member.number)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the next read takes %v, want %v", when, got, want)
		}
	}
	order("without an event", windowReadinessWokenDue)
	order("without an event, at the minute", windowReadinessDue, 6)

	event(9)
	event(7)
	event(9)
	stageReadinessMember(t, r, 8)
	routeReadinessPush(t, r, "main", "base", "base-2", false)
	order("after the events", windowReadinessWokenDue, 8, 9, 7)
	order("after the events, at the minute", windowReadinessDue, 8, 9, 7, 6)

	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness_fence = github_readiness_fence - 'event_at' where number = 9`); err != nil {
		t.Fatal(err)
	}
	order("with a row that an older release wrote", windowReadinessWokenDue, 8, 7, 9)

	readOwedReadiness(t, r)
	order("after the read", windowReadinessWokenDue)
	event(7)
	event(9)
	event(7)
	order("after new events", windowReadinessWokenDue, 7, 9)
}
