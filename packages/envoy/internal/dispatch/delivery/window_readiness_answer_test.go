package delivery

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type reviewedReadinessPull struct {
	number int
	base   string
}

func seedReviewedReadinessPulls(t *testing.T, r *WindowReconcile, pulls ...reviewedReadinessPull) {
	t.Helper()
	ctx := t.Context()
	numbers := make([]int, 0, len(pulls))
	var tasks []workflowstore.PlanTask
	for _, pull := range pulls {
		numbers = append(numbers, pull.number)
		work, review := fmt.Sprintf("work-%d", pull.number), fmt.Sprintf("review-%d", pull.number)
		tasks = append(tasks,
			workflowstore.PlanTask{ID: work, Role: "implementer"},
			workflowstore.PlanTask{ID: review, Role: "reviewer", Needs: &[]string{work}},
			workflowstore.PlanTask{ID: fmt.Sprintf("next-%d", pull.number), Role: "implementer", Needs: &[]string{review}})
	}
	nameReadinessTasks(t, r, tasks, numbers...)
	for _, pull := range pulls {
		if _, err := r.pool.Exec(ctx, `update pull_request_heads set base_ref = $3 where repo = $1 and number = $2`,
			readinessReadsRepo, pull.number, pull.base); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `
			with task as (
				select task->>'id' as id, task from jsonb_array_elements($3::jsonb) task
				where task->>'id' in ('work-' || $2::integer, 'review-' || $2::integer)
			), slot as (
				update workflow_task_slots s set attempt = gen_random_uuid() from task
				where s.issue_key = 'LINK-1' and s.task_id = task.id
				returning s.issue_key, s.task_key, s.task_id, s.attempt, task.task
			), attempt as (
				insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
				select issue_key, attempt, task_key, task_id, gen_random_uuid(), 'LINK', 'f515dcaf-6e70-4b49-91f8-fd014db0bdea', 1, task from slot
				returning issue_key, id, task_id
			), input as (
				insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
				select review.issue_key, review.id, work.id, true from attempt review join attempt work using (issue_key)
				where review.task_id like 'review-%' and work.task_id like 'work-%'
			), launch as (
				insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
				select a.issue_key, a.id, 1, a.task_id, 'task', 0, 1, 'session-' || a.task_id, gen_random_uuid(),
					jsonb_build_object('workspace', 'pod', 'repository', $1::text, 'pull_request', $2::integer, 'revision', h.head_sha)
				from attempt a join pull_request_heads h on h.repo = $1 and h.number = $2
				returning issue_key, run_id, launch, task, placement
			)
			insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, result_pull_request)
			select issue_key, run_id, launch, 'done', case when task like 'review-%' then 'pass' else '' end, placement->>'revision', '{}', 'pass',
				case when task like 'work-%' then jsonb_build_object('repository', $1::text, 'number', $2::integer) end
			from launch`, readinessReadsRepo, pull.number, tasks); err != nil {
			t.Fatal(err)
		}
	}
}

func newReviewedReadiness(t *testing.T, pulls ...reviewedReadinessPull) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	return newReviewedReadinessWithClock(t, clocktest.New(windowTestStart), pulls...)
}

func newReviewedReadinessWithClock(t *testing.T, clock clock.Clock, pulls ...reviewedReadinessPull) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	fake.readinessBranchRules, fake.readinessRuleTime = []any{}, func(string) {}
	fake.pulls = nil
	for _, pull := range pulls {
		fake.pulls = append(fake.pulls, namedReadinessPull(pull.number, "base"))
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedReviewedReadinessPulls(t, r, pulls...)
	for _, pull := range pulls {
		fake.setPull(answerReadiness(pull.number, pull.base, "base", "base", 0))
	}
	return r, fake
}

func readOwedReadiness(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if err := r.refreshGitHubReadiness(t.Context()); err != nil && !errors.Is(err, errReadinessIncomplete) {
		t.Fatal(err)
	}
}

func routeReadinessPull(t *testing.T, r *WindowReconcile, action string, number int, head, base, at string) {
	t.Helper()
	body := windowPullRequestBody(action, number, head, at, 1, 2, 1)
	body["pull_request"].(map[string]any)["base"].(map[string]any)["ref"] = base
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{readinessReadsRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	event := windowBodyEnvelope(t, fmt.Sprintf("%s-%d-%s", action, number, at), fmt.Sprintf("pr.%d", number), "pull_request", body)
	if _, err := in.route(t.Context(), nil, event); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = $3, base_ref = $4, verified_repository_head_sha = $3
		where repo = $1 and number = $2`,
		readinessReadsRepo, number, head, base); err != nil {
		t.Fatal(err)
	}
}

func routeReadinessPush(t *testing.T, r *WindowReconcile, branch, before, after string, forced bool) {
	t.Helper()
	body := windowPushBody(before, after, "unrelated.txt")
	body["ref"], body["forced"], body["deleted"] = "refs/heads/"+branch, forced, strings.Trim(after, "0") == ""
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{readinessReadsRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	event := windowBodyEnvelope(t, "push-"+branch+"-"+after, "push.branch."+branch, "push", body)
	if _, err := in.route(t.Context(), nil, event); err != nil {
		t.Fatal(err)
	}
}

func moveReviewedHead(t *testing.T, r *WindowReconcile, number int, from, to string) {
	t.Helper()
	routeReadinessPull(t, r, "synchronize", number, to, "main", "2026-09-03T12:04:00Z")
	if _, err := r.pool.Exec(t.Context(), `
		with launch as (
			update workflow_run_launches set placement = jsonb_set(placement, '{revision}', to_jsonb($2::text))
			where issue_key = 'LINK-1' and placement->>'revision' = $1
		)
		update workflow_run_reports set commit_id = $2 where issue_key = 'LINK-1' and commit_id = $1`, from, to); err != nil {
		t.Fatal(err)
	}
}

func answerAtHead(head, mergedHead, mergedOnto string) map[string]any {
	p := answerReadiness(7, "main", "base", mergedOnto, 0)
	p["headRefOid"] = head
	p["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{
		map[string]any{"oid": mergedOnto}, map[string]any{"oid": mergedHead}}}
	return p
}

func answerAfterBaseChange(base, tip, mergedOnto string, changed, merged time.Time) map[string]any {
	p := answerReadiness(7, base, tip, mergedOnto, 0)
	p["baseRefOid"] = tip
	p["potentialMergeCommit"].(map[string]any)["committedDate"] = merged.UTC().Format(time.RFC3339)
	p["timelineItems"] = map[string]any{"nodes": []any{
		map[string]any{"__typename": "BaseRefChangedEvent", "createdAt": changed.UTC().Format(time.RFC3339)}}}
	return p
}

func requireNextTasks(t *testing.T, r *WindowReconcile, when string, want map[int]bool) {
	t.Helper()
	snapshot, err := workflowstore.ReadTaskWorkflow(t.Context(), r.pool, "LINK-1")
	if err != nil {
		t.Fatal(err)
	}
	for number, ready := range want {
		slot := snapshot.Slot(fmt.Sprintf("default/next-%d", number))
		if slot == nil {
			t.Fatalf("%s: no slot for the task after the review of #%d", when, number)
		}
		if slot.Ready != ready {
			t.Errorf("%s: the task after the review of #%d is ready=%t, want %t (GitHub readiness %+v)",
				when, number, slot.Ready, ready, snapshot.Pull(readinessReadsRepo, number).GitHubReadiness)
		}
	}
}

func answerReadiness(number int, base, tip, mergedOnto string, requests int) map[string]any {
	p := namedReadinessPull(number, mergedOnto)
	p["baseRefName"], p["baseRefOid"] = base, mergedOnto
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": tip}}
	p["reviewRequests"] = map[string]any{"totalCount": requests}
	p["potentialMergeCommit"].(map[string]any)["committedDate"] = "2026-09-03T12:00:00Z"
	p["timelineItems"] = map[string]any{"nodes": []any{}}
	return p
}

// TestTheNextStepStartsWhileTheBaseGetsAPushEveryNineSeconds moves each base before and after the read that brings
// the last fact, as a base does that gets a push every few seconds. GitHub's answer then stands on a
// commit that the base branch has left.
func TestTheNextStepStartsWhileTheBaseGetsAPushEveryNineSeconds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const release = "release/1.0"
	pulls := []reviewedReadinessPull{{7, "main"}, {8, release}}
	r, fake := newReviewedReadiness(t, pulls...)
	tips := map[string]string{"main": "base", release: "base"}
	answer := func(mergedOnto map[string]string, requests int) {
		for _, pull := range pulls {
			fake.setPull(answerReadiness(pull.number, pull.base, tips[pull.base], mergedOnto[pull.base], requests))
		}
	}
	computed := map[string]string{"main": "base", release: "base"}
	answer(computed, 1)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	requireNextTasks(t, r, "while a review request is open", map[int]bool{7: false, 8: false})

	pushes := 0
	push := func() {
		t.Helper()
		pushes++
		for _, pull := range pulls {
			before, after := tips[pull.base], fmt.Sprintf("%s-tip-%d", pull.base[:4], pushes)
			routeTaskReadinessPush(t, r, pull.base, before, after, "")
			tips[pull.base] = after
		}
	}
	for range 3 {
		push()
	}
	requireNextTasks(t, r, "after pushes, with the review request open", map[int]bool{7: false, 8: false})

	answer(computed, 0)
	event := readinessReadsIntake(t, r)
	for _, pull := range pulls {
		event(pull.number, pull.base)
	}
	if err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	requireNextTasks(t, r, "after the read of the last fact", map[int]bool{7: true, 8: true})
	for range 3 {
		push()
		requireNextTasks(t, r, fmt.Sprintf("after push %d", pushes), map[int]bool{7: true, 8: true})
	}
}

// TestAFirstAnswerIsNeverOneOfTheFormerHeadOrBase has GitHub answer with the former head or base
// branch until it has computed the new one.
func TestAFirstAnswerIsNeverOneOfTheFormerHeadOrBase(t *testing.T) {
	t.Parallel()
	const release = "release/1.0"
	waits := func(t *testing.T, r *WindowReconcile, when string) {
		t.Helper()
		for read := range 3 {
			readOwedReadiness(t, r)
			requireNextTasks(t, r, fmt.Sprintf("%s, read %d", when, read+1), map[int]bool{7: false})
			passReadinessTime(t, r, 15*time.Minute)
		}
	}
	t.Run("a new head", func(t *testing.T) {
		t.Parallel()
		r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
		readOwedReadiness(t, r)
		requireNextTasks(t, r, "at the first head", map[int]bool{7: true})
		moveReviewedHead(t, r, 7, "head-7", "head-7b")
		requireNextTasks(t, r, "after the new head", map[int]bool{7: false})
		fake.setPull(answerAtHead("head-7b", "head-7", "base"))
		waits(t, r, "with the merge of the former head")
		fake.setPull(answerAtHead("head-7b", "head-7b", "earlier-base"))
		readOwedReadiness(t, r)
		requireNextTasks(t, r, "with the merge of the new head onto an earlier commit of the base", map[int]bool{7: true})
	})
	for _, tc := range []struct {
		name, mergedOnto string
		atOnce           bool
	}{
		{"a new base branch, merged onto its tip", "release-tip", true},
		{"a new base branch, merged onto an earlier commit", "release-earlier", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
			readOwedReadiness(t, r)
			requireNextTasks(t, r, "at the first base branch", map[int]bool{7: true})
			changed := time.Now().Add(-6 * time.Hour)
			routeReadinessPull(t, r, "edited", 7, "head-7", release, "2026-09-03T12:04:00Z")
			requireNextTasks(t, r, "after the change", map[int]bool{7: false})
			fake.setPull(answerAfterBaseChange(release, "release-tip", "base", changed, changed.Add(-time.Minute)))
			waits(t, r, "with the merge onto the former base branch")

			fake.setPull(answerAfterBaseChange(release, "release-tip", tc.mergedOnto, changed, changed.Add(time.Minute)))
			readOwedReadiness(t, r)
			requireNextTasks(t, r, "with the first merge onto the new base branch", map[int]bool{7: tc.atOnce})
			passReadinessTime(t, r, 30*time.Second)
			routeReadinessPull(t, r, "review_request_removed", 7, "head-7", release, "2026-09-03T12:05:00Z")
			readOwedReadiness(t, r)
			requireNextTasks(t, r, "with the same answer within a minute", map[int]bool{7: tc.atOnce})
			passReadinessTime(t, r, 30*time.Second)
			routeReadinessPull(t, r, "review_request_removed", 7, "head-7", release, "2026-09-03T12:06:00Z")
			readOwedReadiness(t, r)
			requireNextTasks(t, r, "with the same answer a minute later", map[int]bool{7: true})
		})
	}
}

func requireStoredConflict(t *testing.T, r *WindowReconcile, when, want string) {
	t.Helper()
	if got := readGitHubReadinessTest(t, r)["conflict"]; got != want {
		t.Fatalf("%s: the stored answer is %v, want %s", when, got, want)
	}
}

// TestWhatEndsAnAnswerAboutAConflict sends each event that can change the merge of a pull request,
// and has GitHub answer UNKNOWN after it.
func TestWhatEndsAnAnswerAboutAConflict(t *testing.T) {
	t.Parallel()
	const release = "release/1.0"
	pending := func(base string) map[string]any {
		p := answerReadiness(7, base, "base-2", "base", 0)
		p["mergeable"], p["potentialMergeCommit"] = "UNKNOWN", nil
		return p
	}
	conflicting := func(p map[string]any) map[string]any {
		p["mergeable"], p["potentialMergeCommit"] = "CONFLICTING", nil
		p["baseRefOid"] = "earlier-base"
		return p
	}
	for _, branch := range []string{"main", release} {
		for _, push := range []struct {
			name, after  string
			forced, ends bool
		}{
			{"an ordinary push", "base-2", false, false},
			{"a forced push", "base-2", true, true},
			{"a deletion", strings.Repeat("0", 40), false, true},
		} {
			t.Run(push.name+" of "+branch, func(t *testing.T) {
				t.Parallel()
				r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, branch})
				readOwedReadiness(t, r)
				requireNextTasks(t, r, "before the push", map[int]bool{7: true})
				routeReadinessPush(t, r, branch, "base", push.after, push.forced)
				requireNextTasks(t, r, "after the push", map[int]bool{7: !push.ends})
				fake.setPull(pending(branch))
				routeReadinessPull(t, r, "review_request_removed", 7, "head-7", branch, "2026-09-03T12:05:00Z")
				readOwedReadiness(t, r)
				requireNextTasks(t, r, "after GitHub answered UNKNOWN", map[int]bool{7: !push.ends})
			})
			t.Run(push.name+" of "+branch+" with a conflict", func(t *testing.T) {
				t.Parallel()
				r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, branch})
				readOwedReadiness(t, r)
				fake.setPull(conflicting(answerReadiness(7, branch, "base", "base", 0)))
				routeReadinessPull(t, r, "review_request_removed", 7, "head-7", branch, "2026-09-03T12:04:00Z")
				readOwedReadiness(t, r)
				requireStoredConflict(t, r, "at the first answer for a head and base that merged before", "CONFLICTING")
				routeReadinessPush(t, r, branch, "base", push.after, push.forced)
				fake.setPull(pending(branch))
				routeReadinessPull(t, r, "review_request_removed", 7, "head-7", branch, "2026-09-03T12:05:00Z")
				readOwedReadiness(t, r)
				want := "CONFLICTING"
				if push.ends {
					want = "UNKNOWN"
				}
				requireStoredConflict(t, r, "after the push and GitHub's UNKNOWN", want)
			})
		}
	}
	for _, change := range []string{"a new head", "a new base branch"} {
		t.Run(change+" and then a conflict", func(t *testing.T) {
			t.Parallel()
			r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
			readOwedReadiness(t, r)
			head, base := "head-7b", "main"
			if change == "a new head" {
				moveReviewedHead(t, r, 7, "head-7", head)
				fake.setPull(conflicting(answerAtHead(head, head, "base")))
			} else {
				head, base = "head-7", release
				routeReadinessPull(t, r, "edited", 7, head, base, "2026-09-03T12:04:00Z")
				changed := time.Now().Add(-6 * time.Hour)
				fake.setPull(conflicting(answerAfterBaseChange(base, "release-tip", "release-tip", changed, changed)))
			}
			for read, want := range []string{"UNKNOWN", "UNKNOWN", "NO"} {
				readOwedReadiness(t, r)
				requireTaskReadiness(t, r, fmt.Sprintf("read %d of CONFLICTING, 30 seconds apart", read+1), map[int]string{7: want})
				passReadinessTime(t, r, 30*time.Second)
				routeReadinessPull(t, r, "review_request_removed", 7, head, base, fmt.Sprintf("2026-09-03T12:05:0%dZ", read))
			}
		})
	}
	t.Run("a pull request that comes back into the set", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
		readOwedReadiness(t, r)
		requireNextTasks(t, r, "in the set", map[int]bool{7: true})
		cancel := func(cancelled bool) {
			t.Helper()
			if _, err := r.pool.Exec(ctx, `update workflow_task_slots set cancelled = $1
				where issue_key = 'LINK-1' and task_id not in ('work-7', 'review-7')`, cancelled); err != nil {
				t.Fatal(err)
			}
		}
		cancel(true)
		if err := r.sweepGitHubReadiness(ctx); err != nil {
			t.Fatal(err)
		}
		requireTaskReadiness(t, r, "outside the set", map[int]string{7: "UNKNOWN"})
		cancel(false)
		requireNextTasks(t, r, "back in the set, before a read", map[int]bool{7: false})
		fake.takeReadsOf(7)
		readOwedReadiness(t, r)
		if got := fake.takeReadsOf(7); got != 1 {
			t.Errorf("the pull request that came back was read %d times, want 1", got)
		}
		requireNextTasks(t, r, "back in the set, after a read", map[int]bool{7: true})
	})
}

func waitFromAnotherIssue(t *testing.T, r *WindowReconcile) {
	t.Helper()
	ctx := t.Context()
	if _, err := r.pool.Exec(ctx, `
		with dropped as (update workflow_task_slots set cancelled = true where issue_key = 'LINK-1' and task_id not in ('work-7', 'review-7'))
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('LINK-2', 'LINK', 2, 'the other issue', 'todo', '{"kind":"system","id":"test"}', 'b')`); err != nil {
		t.Fatal(err)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	generation, source := int64(1), workflowstore.PlanSourceDefault
	plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{ID: "2fa457fb-7807-4e48-a453-27cd40560d2a", Issue: "LINK-2",
		Generation: &generation, Source: &source, Tasks: []workflowstore.PlanTask{{ID: "next-7", Role: "implementer",
			QualifiedNeeds: []workflowstore.TaskNeed{{Reference: "LINK-1/review-7", Issue: "LINK-1", TaskKey: "default/review-7"}}}},
	}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, "LINK-2", nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAnUnknownAnswerIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, issue := range []string{"LINK-1", "LINK-2"} {
		t.Run("for a task of "+issue, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
			if issue == "LINK-2" {
				waitFromAnotherIssue(t, r)
			}
			ready := func() bool {
				t.Helper()
				snapshot, err := workflowstore.ReadTaskWorkflow(ctx, r.pool, issue)
				if err != nil {
					t.Fatal(err)
				}
				return snapshot.Slot("default/next-7").Ready
			}
			unknown := answerReadiness(7, "main", "base", "base", 0)
			unknown["mergeable"], unknown["potentialMergeCommit"] = "UNKNOWN", nil
			fake.setPull(unknown)
			fake.takeReadsOf(7)
			var at []int
			for minute := range 61 {
				if minute == 20 {
					restarted := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil).WithGitHubReadiness(r.readiness)
					restarted.clock = r.clock
					r = restarted
				}
				readOwedReadiness(t, r)
				if fake.takeReadsOf(7) != 0 {
					at = append(at, minute)
				}
				if ready() {
					t.Fatalf("minute %d: the task started on UNKNOWN", minute)
				}
				passReadinessTime(t, r, time.Minute)
			}
			if want := []int{0, 1, 3, 7, 15, 30, 45, 60}; !slices.Equal(at, want) {
				t.Errorf("the repair asked again at the minutes %v, want %v", at, want)
			}
			fake.setPull(answerReadiness(7, "main", "base", "earlier-base", 0))
			passReadinessTime(t, r, 14*time.Minute)
			readOwedReadiness(t, r)
			if !ready() {
				t.Error("the task did not start once GitHub answered")
			}
		})
	}
	for _, page := range []string{"fails", "is of another commit"} {
		t.Run("where a further page "+page, func(t *testing.T) {
			t.Parallel()
			r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"}, reviewedReadinessPull{8, "main"})
			fake.readinessBranchRules = []any{map[string]any{"type": "required_status_checks", "ruleset_id": 1, "parameters": map[string]any{
				"required_status_checks": []any{map[string]any{"context": "second"}}}}}
			check := func(id int) map[string]any {
				return map[string]any{"id": fmt.Sprint(id), "__typename": "CheckRun", "databaseId": id,
					"name": []string{"first", "second"}[id%10-1], "status": "COMPLETED", "conclusion": "SUCCESS"}
			}
			rollup := func(commit string, id int, more bool) map[string]any {
				return map[string]any{"commit": map[string]any{"oid": commit}, "contexts": map[string]any{"totalCount": 2,
					"pageInfo": map[string]any{"hasNextPage": more, "endCursor": fmt.Sprint(id)}, "nodes": []any{check(id)}}}
			}
			fake.mu.Lock()
			fake.readinessPages = map[string]map[string]any{"head-7:71": rollup("head-7", 72, false), "head-8:81": rollup("head-8", 82, false)}
			if page == "fails" {
				fake.refusedPages = map[string]bool{"head-7:71": true}
			} else {
				fake.readinessPages["head-7:71"] = rollup("another-head", 72, false)
			}
			fake.mu.Unlock()
			for _, number := range []int{7, 8} {
				p := answerReadiness(number, "main", "base", "base", 0)
				p["statusCheckRollup"] = rollup(fmt.Sprintf("head-%d", number), number*10+1, true)
				fake.setPull(p)
			}
			readOwedReadiness(t, r)
			requireNextTasks(t, r, "with that page", map[int]bool{7: false, 8: true})
			fake.mu.Lock()
			fake.refusedPages, fake.readinessPages["head-7:71"] = nil, rollup("head-7", 72, false)
			fake.mu.Unlock()
			passReadinessTime(t, r, time.Minute)
			readOwedReadiness(t, r)
			requireNextTasks(t, r, "after the page was read again", map[int]bool{7: true, 8: true})
		})
	}
}

// TestNoMergeRestsOnAStoredAnswerAboutAConflict stores each answer in turn. The merge window's verdict, the
// delivery of the work and what holds the issue open stay the same.
func TestNoMergeRestsOnAStoredAnswerAboutAConflict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
	readOwedReadiness(t, r)
	type decisions struct {
		Window    mergewindow.Evaluation
		Removals  mergewindow.TailPlan
		Delivered bool
		Holding   []string
	}
	decide := func() decisions {
		t.Helper()
		snapshot, err := windowAttributor().LoadEveryWindowSnapshot(ctx, r.pool, readinessReadsRepo, windowTestStart)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		workflow, err := workflowstore.ReadTaskWorkflowForClose(ctx, tx, "LINK-1", nil)
		if err != nil {
			t.Fatal(err)
		}
		made := decisions{Window: mergewindow.Evaluate(snapshot, nil), Removals: mergewindow.TailRemovals(snapshot),
			Delivered: workflow.Attempt(workflow.Slot("default/work-7").Attempt).Delivered}
		for _, pull := range workflow.PullRequestsForClose() {
			made.Holding = append(made.Holding, fmt.Sprintf("%s#%d %s", pull.Repository, pull.Number, pull.State))
		}
		return made
	}
	for _, state := range []string{"open", "merged"} {
		if state == "merged" {
			if _, err := r.pool.Exec(ctx, `update pull_request_heads set state = 'merged', merge_commit_sha = 'merged-7', merged_at = now() where number = 7`); err != nil {
				t.Fatal(err)
			}
		}
		var first decisions
		for i, conflict := range []string{"MERGEABLE", "CONFLICTING", "UNKNOWN"} {
			if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
				set github_readiness = jsonb_set(github_readiness, '{conflict}', to_jsonb($1::text)) where number = 7`, conflict); err != nil {
				t.Fatal(err)
			}
			got := decide()
			if i == 0 {
				first = got
				if state == "open" && (got.Delivered || len(got.Holding) != 1) {
					t.Fatalf("with an open pull request and MERGEABLE stored: delivered=%t, held open by %v", got.Delivered, got.Holding)
				}
				continue
			}
			if !reflect.DeepEqual(got, first) {
				t.Errorf("%s: the stored %s changed the decisions from %+v to %+v", state, conflict, first, got)
			}
		}
	}
}

// TestAnOlderReleaseCountsNoAnswerForAnEarlierBase holds what an older release compares: the stored
// base with the tip, and GitHub's ids of a conflict with those of the pull request.
func TestAnOlderReleaseCountsNoAnswerForAnEarlierBase(t *testing.T) {
	t.Parallel()
	r, fake := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
	fake.setPull(answerReadiness(7, "main", "base", "earlier-base", 0))
	readOwedReadiness(t, r)
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "MERGEABLE" || got["base"] != "earlier-base" {
		t.Errorf("a merge onto an earlier commit is stored as %v at base %v, want MERGEABLE at earlier-base", got["conflict"], got["base"])
	}
	conflicting := answerReadiness(7, "main", "base", "base", 0)
	conflicting["mergeable"], conflicting["potentialMergeCommit"], conflicting["baseRefOid"] = "CONFLICTING", nil, "earlier-base"
	conflicting["fullDatabaseId"], conflicting["repository"] = "700", map[string]any{"fullDatabaseId": "300"}
	fake.setPull(conflicting)
	routeReadinessPull(t, r, "review_request_removed", 7, "head-7", "main", "2026-09-03T12:04:00Z")
	readOwedReadiness(t, r)
	got := readGitHubReadinessTest(t, r)
	if ids := fmt.Sprint(got["conflict_pull"]); got["conflict"] != "CONFLICTING" || ids != "map[pull_id:700 repository_id:300]" {
		t.Errorf("the conflict is stored as %v of %s, want CONFLICTING of pull 700 in 300", got["conflict"], ids)
	}
	if got["repository_id"] != nil || got["pull_id"] != nil {
		t.Errorf("a conflict with an earlier base names the pull request to an older release: %v, %v", got["repository_id"], got["pull_id"])
	}
}

// TestAnAnswerOfAnOlderReleaseCountsAtTheTipOnly leaves out the read time that an older release does
// not store, and has an older process handle a forced push.
func TestAnAnswerOfAnOlderReleaseCountsAtTheTipOnly(t *testing.T) {
	t.Parallel()
	t.Run("a row that it wrote", func(t *testing.T) {
		t.Parallel()
		r, _ := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
		readOwedReadiness(t, r)
		if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness = github_readiness - 'conflict_read_at'`); err != nil {
			t.Fatal(err)
		}
		requireNextTasks(t, r, "at the tip", map[int]bool{7: true})
		routeReadinessPush(t, r, "main", "base", "base-2", false)
		requireNextTasks(t, r, "after a push", map[int]bool{7: false})
	})
	t.Run("a forced push that it handled", func(t *testing.T) {
		t.Parallel()
		r, _ := newReviewedReadiness(t, reviewedReadinessPull{7, "main"})
		readOwedReadiness(t, r)
		requireNextTasks(t, r, "before the push", map[int]bool{7: true})
		push := windowEnvelope{repo: readinessReadsRepo, p: map[string]string{"ref": "refs/heads/main", "before": "base", "after": "base-2",
			"forced": "true", "pushed_at": "2026-09-03T12:05:00Z"}}
		if _, err := recordWindowPush(t.Context(), r.pool, push); err != nil {
			t.Fatal(err)
		}
		requireStoredConflict(t, r, "after the push", "MERGEABLE")
		requireNextTasks(t, r, "after the push", map[int]bool{7: false})
	})
}
