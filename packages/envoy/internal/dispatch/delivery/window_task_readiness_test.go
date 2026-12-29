package delivery

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestCommittedWindowReadinessReachesNativeTask(t *testing.T) {
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	r.WithHeads(windowAttributor(), events.NewBroker())
	seedWindowRepository(t, ctx, r.pool)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{"acme/widgets"}); err != nil {
		t.Fatal(err)
	}
	seedLinkIssues(t, ctx, r.pool, 1)
	const (
		repository = "acme/widgets"
		issue      = "LINK-1"
		number     = 7
		wake       = "workflow.task.github_readiness.changed"
	)
	oldHead, currentHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	setHead := func(head string) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `update pull_request_heads
			set head_sha = $1, issue_key = $2, attribution_complete = true,
			    event_at = now(), verified_repository_head_sha = $1,
			    verified_head_repository = repo, verified_repository_event_at = now()
			where repo = $3 and number = $4`, head, issue, repository, number); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set head_sha = $1 where repo = $2 and number = $3`,
			head, repository, number); err != nil {
			t.Fatal(err)
		}
	}
	setHead(oldHead)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	generation, source := int64(1), workflowstore.PlanSourceDefault
	actor := model.Actor{Kind: "system", ID: "test"}
	plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: "2fa457fb-7807-4e48-a453-27cd40560d2a", Issue: issue, Generation: &generation, Source: &source,
		Tasks: []workflowstore.PlanTask{
			{ID: "work", Role: "implementer"},
			{ID: "review", Role: "reviewer", Needs: &[]string{"work"}},
		},
	}, actor, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, issue, nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ($1, $2, $3, 'default/work')`, repository, number, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update issues set last_seq = 9 where key = $1`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update workflow_task_slots set readiness_revision = 4
		where issue_key = $1 and task_key = 'default/review'`, issue); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	before, err := workflowstore.ReadTaskWorkflow(ctx, r.pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	if review := before.Slot("default/review"); before.Revision != 9 || review == nil || review.ReadinessRevision != 4 || review.Ready {
		t.Fatalf("before the commit: workflow revision %d, review slot %+v, want revision 9 and review revision 4 / false", before.Revision, review)
	}
	read := func(t *testing.T, head string) *workflowstore.TaskPull {
		t.Helper()
		snapshot, err := workflowstore.ReadTaskWorkflow(ctx, r.pool, issue)
		if err != nil {
			t.Fatal(err)
		}
		pull := snapshot.Pull(repository, number)
		if !snapshot.Plan.TaskForm() || pull == nil || pull.Head != head {
			t.Fatalf("native pull at %s: %+v", head, pull)
		}
		return pull
	}
	if first := read(t, oldHead).GitHubReadiness; first == nil || first.State != "UNKNOWN" {
		t.Fatalf("configured repository before its first observation: %+v, want UNKNOWN", first)
	}
	repo, err := settingRepo(repository)
	if err != nil {
		t.Fatal(err)
	}
	writeWithRules := func(t *testing.T, head, review string, at time.Time, rules *mergewindow.GitHubReadinessRules, approvals int) {
		t.Helper()
		pull := windowGitHubPull{Number: number, Head: head, BaseRef: "main", State: "OPEN", Mergeable: "MERGEABLE"}
		observation := &mergewindow.GitHubReadiness{Head: head, BaseRef: "main", Base: "base", Review: review, Conflict: "MERGEABLE",
			ReadAt: at, Rules: rules, HeadApprovals: approvals, OpenReviewRequests: new(0)}
		if _, err := r.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, at, observation, nil); err != nil {
			t.Fatal(err)
		}
	}
	rules := &mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}
	write := func(t *testing.T, head, review string, at time.Time) {
		t.Helper()
		writeWithRules(t, head, review, at, rules, 1)
	}
	for _, tc := range []struct {
		name, current, observed, review, expected string
		at                                        time.Time
		wakes                                     int
	}{
		{"exact_head", oldHead, oldHead, "APPROVED", "YES", windowTestStart, 1},
		{"reversed_stale_input", currentHead, oldHead, "APPROVED", "STALE", windowTestStart.Add(-time.Second), 0},
		{"unknown", currentHead, currentHead, "", "UNKNOWN", windowTestStart.Add(time.Second), 1},
		{"real_readiness_denial", currentHead, currentHead, "REVIEW_REQUIRED", "NO", windowTestStart.Add(2 * time.Second), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setHead(tc.current)
			start := time.Now()
			write(t, tc.observed, tc.review, tc.at)
			if tc.name == "real_readiness_denial" {
				write(t, oldHead, "APPROVED", windowTestStart.Add(3*time.Second))
			}
			var storedHead, storedReview string
			if err := r.pool.QueryRow(ctx, `select github_readiness->>'head', github_readiness->>'review'
				from pull_request_window_facts where repo = $1 and number = $2`, repository, number).Scan(&storedHead, &storedReview); err != nil {
				t.Fatal(err)
			}
			if storedHead != tc.observed || storedReview != tc.review {
				t.Fatalf("committed observation (%s, %q), want (%s, %q)", storedHead, storedReview, tc.observed, tc.review)
			}
			body, err := json.Marshal(read(t, tc.current))
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				GitHubReadiness struct {
					State string `json:"state"`
					Head  string `json:"head"`
				} `json:"github_readiness"`
			}
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Fatal(err)
			}
			var early int
			if err := r.pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2`, issue, wake).Scan(&early); err != nil {
				t.Fatal(err)
			}
			if early != 0 {
				t.Errorf("%d typed wakes appeared before the committed observation was settled", early)
			}
			settle, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer settle.Rollback(ctx)
			wakes, err := TakeWindowTaskReadinessWakes(ctx, settle, issue)
			if err != nil {
				t.Fatal(err)
			}
			if err := settle.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			t.Logf("committed (%s, %q) to native snapshot and wake obligation in %s", storedHead, storedReview, time.Since(start))
			if got := wire.GitHubReadiness; got.State != tc.expected || got.Head != tc.observed {
				t.Errorf("native recipient observed %+v, want %s at %s", got, tc.expected, tc.observed)
			}
			if len(wakes) != tc.wakes {
				t.Errorf("committed wake obligations = %+v, want %d", wakes, tc.wakes)
			} else if len(wakes) == 1 && (wakes[0].Repository != repository || wakes[0].Number != number || wakes[0].Head != tc.current) {
				t.Errorf("wake names %+v, want %s#%d at %s", wakes[0], repository, number, tc.current)
			}
		})
	}
	t.Run("a preceding writer invalidates and restores the same approval", func(t *testing.T) {
		take := func(want int) {
			t.Helper()
			tx, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			got, err := TakeWindowTaskReadinessWakes(ctx, tx, issue)
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if len(got) != want || want == 1 && (got[0].Head != currentHead || got[0].Number != number || got[0].Repository != repository) {
				t.Errorf("native readiness wakes = %+v, want %d for the current pull", got, want)
			}
		}
		write(t, currentHead, "APPROVED", windowTestStart.Add(4*time.Second))
		take(1)
		replaceReview := func(review string) {
			t.Helper()
			if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
				set github_readiness = jsonb_set(github_readiness, '{review}', to_jsonb($3::text))
				where repo = $1 and number = $2`, repository, number, review); err != nil {
				t.Fatal(err)
			}
		}
		replaceReview("")
		take(1)
		replaceReview("APPROVED")
		take(1)
		replaceReview("APPROVED")
		take(0)
	})
	t.Run("approval requires known branch policy", func(t *testing.T) {
		writeWithRules(t, currentHead, "APPROVED", windowTestStart.Add(5*time.Second), nil, 1)
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != "UNKNOWN" {
			t.Fatalf("approval with unread branch policy: %+v, want UNKNOWN", got)
		}
		requireApproval := *rules
		requireApproval.Reviews.Approvals = 1
		writeWithRules(t, currentHead, "NONE", windowTestStart.Add(6*time.Second), &requireApproval, 0)
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != "UNKNOWN" {
			t.Fatalf("no approval where one is required: %+v, want UNKNOWN", got)
		}
		writeWithRules(t, currentHead, "APPROVED", windowTestStart.Add(7*time.Second), &requireApproval, 0)
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != "UNKNOWN" {
			t.Fatalf("aggregate approval without a review at the current head: %+v, want UNKNOWN", got)
		}
		writeWithRules(t, currentHead, "APPROVED", windowTestStart.Add(8*time.Second), &requireApproval, 1)
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != "YES" || got.Head != currentHead {
			t.Fatalf("approval with known branch policy: %+v, want YES at %s", got, currentHead)
		}
		requireApproval.Reviews.CodeOwners = true
		writeWithRules(t, currentHead, "APPROVED", windowTestStart.Add(9*time.Second), &requireApproval, 1)
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != "UNKNOWN" {
			t.Fatalf("approval with unresolved code-owner evidence: %+v, want UNKNOWN", got)
		}
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness =
			jsonb_set(github_readiness, '{all_approvals_current}', 'true') where repo = $1 and number = $2`, repository, number); err != nil {
			t.Fatal(err)
		}
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != "YES" {
			t.Fatalf("code-owner decision with all approvals on the current head: %+v, want YES", got)
		}
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness =
			jsonb_set(github_readiness, '{open_review_requests}', '1') where repo = $1 and number = $2`, repository, number); err != nil {
			t.Fatal(err)
		}
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != "NO" {
			t.Fatalf("approval with an open review request: %+v, want NO", got)
		}
	})
	for _, immediate := range []bool{true, false} {
		name := "trunk push defers readiness debt until commit"
		if immediate {
			name = "control locks debt during the trunk push"
		}
		t.Run(name, func(t *testing.T) {
			sweep, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer sweep.Rollback(ctx)
			moved, err := recordWindowTaskBase(ctx, sweep, repository, "main", "new-tip", time.Now())
			if err != nil || !moved {
				t.Fatalf("record the uncommitted tip: moved=%t, %v", moved, err)
			}
			push, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer push.Rollback(ctx)
			if immediate {
				if _, err := push.Exec(ctx, `set constraints owe_workflow_task_readiness_trunk immediate`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := push.Exec(ctx, `update merge_window_repositories
				set base_sha = 'new-tip', base_moved_at = clock_timestamp() where repo = $1`, repository); err != nil {
				t.Fatal(err)
			}
			if _, err := sweep.Exec(ctx, `set local lock_timeout = '250ms'`); err != nil {
				t.Fatal(err)
			}
			err = oweWindowTaskReadiness(ctx, sweep, repository, 0, "main")
			if immediate {
				if err == nil || !strings.Contains(err.Error(), "SQLSTATE 55P03") {
					t.Fatalf("sweep against an immediate trunk wake: %v, want debt row lock timeout", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("sweep against a pending trunk update: %v", err)
			}
			if err := sweep.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := advanceWindowTaskBase(ctx, push, repository, "main", "base", "new-tip", nil); err != nil {
				t.Fatal(err)
			}
			if err := push.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var pending bool
			if err := r.pool.QueryRow(ctx, `select pending from workflow_task_github_readiness_owed where issue_key = $1`, issue).Scan(&pending); err != nil || !pending {
				t.Errorf("wake after the committed base change = %t, %v, want pending", pending, err)
			}
		})
	}
}

func TestABasePushMarksEveryOpenPullRequestOnThatBase(t *testing.T) {
	t.Parallel()
	pulls := []taskReadinessPushPull{
		{number: 7, task: "first", digit: "a", baseRef: "main", baseTip: "base"},
		{number: 8, task: "second", digit: "b", baseRef: "main", baseTip: "base"},
		{number: 9, task: "release", digit: "c", baseRef: "release/1.0", baseTip: "release-tip"},
	}
	r := seedTaskReadinessPushPulls(t, pulls)
	check := func(afterPush bool, wantStates []string) {
		t.Helper()
		for i, entry := range pulls {
			pull := readTaskReadinessPushPull(t, r, entry.number)
			if want := strings.Repeat(entry.digit, 40); pull.Head != want {
				t.Errorf("after push: %t, pull #%d head = %q, want verified head %q", afterPush, entry.number, pull.Head, want)
			}
			if got, want := pull.GitHubReadiness.State, wantStates[i]; got != want {
				t.Errorf("after push: %t, pull #%d readiness = %s, want %s", afterPush, entry.number, got, want)
			}
		}
	}
	check(false, []string{"YES", "YES", "YES"})
	routeTaskReadinessPush(t, r, "main", "base", "base-2", "")
	check(true, []string{"UNKNOWN", "UNKNOWN", "YES"})
}

const taskReadinessPushRepo, taskReadinessPushIssue = "acme/widgets", "LINK-1"

type taskReadinessPushPull struct {
	number  int
	task    string
	digit   string
	headRef string
	baseRef string
	baseTip string
	needs   []string
}

func seedTaskReadinessPushPulls(t *testing.T, pulls []taskReadinessPushPull) *WindowReconcile {
	t.Helper()
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{taskReadinessPushRepo}); err != nil {
		t.Fatal(err)
	}
	seedLinkIssues(t, ctx, r.pool, 1)
	var tasks []workflowstore.PlanTask
	for _, pull := range pulls {
		task := workflowstore.PlanTask{ID: pull.task, Role: "implementer"}
		if len(pull.needs) > 0 {
			task.Needs = &pull.needs
		}
		tasks = append(tasks, task)
		seedReadHead(t, ctx, r.pool, taskReadinessPushRepo, pull.number, "open", taskReadinessPushIssue)
		head := strings.Repeat(pull.digit, 40)
		if _, err := r.pool.Exec(ctx, `update pull_request_heads
			set base_ref = $3, head_sha = $4, head_ref = coalesce(nullif($5, ''), head_ref),
			    verified_repository_head_sha = $4, verified_head_repository = repo,
			    verified_repository_event_at = now(), event_at = now()
			where repo = $1 and number = $2`, taskReadinessPushRepo, pull.number, pull.baseRef, head, pull.headRef); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	generation, source := int64(1), workflowstore.PlanSourceDefault
	plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: "f515dcaf-6e70-4b49-91f8-fd014db0bdea", Issue: taskReadinessPushIssue,
		Generation: &generation, Source: &source, Tasks: tasks,
	}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, taskReadinessPushIssue, nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	for _, pull := range pulls {
		if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			values ($1, $2, $3, $4)`, taskReadinessPushRepo, pull.number, taskReadinessPushIssue, "default/"+pull.task); err != nil {
			t.Fatal(err)
		}
		if _, err := recordWindowTaskBase(ctx, tx, taskReadinessPushRepo, pull.baseRef, pull.baseTip, windowTestStart); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select repo, number, head_sha, jsonb_build_object('head', head_sha, 'base_ref', base_ref, 'base', $3::text,
				'conflict', 'MERGEABLE', 'review', 'NONE', 'open_review_requests', 0,
				'rules', jsonb_build_object('ref', base_ref, 'reviews', '{}'::jsonb, 'checks', '{"read":true}'::jsonb))
			from pull_request_heads where repo = $1 and number = $2
			on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
			taskReadinessPushRepo, pull.number, pull.baseTip); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, entry := range pulls {
		pull := readTaskReadinessPushPull(t, r, entry.number)
		if wantHead := strings.Repeat(entry.digit, 40); pull.Head != wantHead || pull.Base != entry.baseRef {
			t.Fatalf("pull #%d = %+v, want the verified head %s against %s", entry.number, pull, wantHead, entry.baseRef)
		}
	}
	return r
}

func readTaskReadinessPushPull(t *testing.T, r *WindowReconcile, number int) *workflowstore.TaskPull {
	t.Helper()
	snapshot, err := workflowstore.ReadTaskWorkflow(t.Context(), r.pool, taskReadinessPushIssue)
	if err != nil {
		t.Fatal(err)
	}
	pull := snapshot.Pull(taskReadinessPushRepo, number)
	if pull == nil || pull.State != "open" || pull.GitHubReadiness == nil {
		t.Fatalf("pull #%d = %+v, want the open pull with typed GitHub readiness", number, pull)
	}
	return pull
}

func routeTaskReadinessPush(t *testing.T, r *WindowReconcile, branch, before, after, topicRepo string) {
	t.Helper()
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{taskReadinessPushRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	body := windowPushBody(before, after, "unrelated.txt")
	body["ref"] = "refs/heads/" + branch
	push := windowBodyEnvelope(t, "task-push-"+branch+"-"+after, "push.branch."+branch, "push", body)
	if topicRepo != "" {
		push.Topic = strings.Replace(push.Topic, "acme.widgets.", topicRepo+".", 1)
	}
	if _, err := in.route(t.Context(), nil, push); err != nil {
		t.Fatal(err)
	}
}

func TestAPushOntoOneTasksBaseMovesOnlyThatTasksRow(t *testing.T) {
	t.Parallel()
	const release = "release/1.0"
	r := seedTaskReadinessPushPulls(t, []taskReadinessPushPull{
		{number: 7, task: "main", digit: "a", baseRef: "main", baseTip: "base"},
		{number: 8, task: "release", digit: "b", baseRef: release, baseTip: "release-tip"},
	})
	check := func(step, wantMain, wantRelease string) {
		t.Helper()
		if got := readTaskReadinessPushPull(t, r, 7).GitHubReadiness.State; got != wantMain {
			t.Errorf("%s: main pull readiness = %s, want %s", step, got, wantMain)
		}
		if got := readTaskReadinessPushPull(t, r, 8).GitHubReadiness.State; got != wantRelease {
			t.Errorf("%s: release pull readiness = %s, want %s", step, got, wantRelease)
		}
	}
	check("before either push", "YES", "YES")
	routeTaskReadinessPush(t, r, release, "release-tip", "release-tip-2", "")
	check("after the release push", "YES", "UNKNOWN")
	routeTaskReadinessPush(t, r, "main", "base", "base-2", "")
	check("after the main push", "UNKNOWN", "UNKNOWN")
}

func TestAPushOfALinkedHeadMovesTheBaseOfEachPullRequestOnIt(t *testing.T) {
	t.Parallel()
	testPushOfLinkedHead(t, "")
}

func TestAPushOfARenamedLinksHeadMovesTheBaseUnderTheRepositoryGitHubPushedTo(t *testing.T) {
	t.Parallel()
	testPushOfLinkedHead(t, "acme/widgets-legacy")
}

func testPushOfLinkedHead(t *testing.T, formerRepo string) {
	t.Helper()
	before, after := strings.Repeat("c", 40), strings.Repeat("d", 40)
	r := seedTaskReadinessPushPulls(t, []taskReadinessPushPull{
		{number: 7, task: "first", digit: "a", baseRef: "main", baseTip: before},
		{number: 8, task: "second", digit: "b", baseRef: "main", baseTip: before},
		{number: 9, task: "release", digit: "c", headRef: "main", baseRef: "release/1.0", baseTip: "release-tip"},
	})
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set base_sha = $2
		where repo = $1`, taskReadinessPushRepo, before); err != nil {
		t.Fatal(err)
	}
	if formerRepo != "" {
		bindTaskReadinessPullUnderFormerName(t, r, formerRepo)
		routeTaskReadinessPush(t, r, "main", before, after, strings.ReplaceAll(formerRepo, "/", "."))
	}
	for number := 7; number <= 9; number++ {
		if pull := readTaskReadinessPushPull(t, r, number); pull.GitHubReadiness.State != "YES" {
			t.Fatalf("before the main push, pull #%d readiness = %s, want YES", number, pull.GitHubReadiness.State)
		}
	}
	routeTaskReadinessPush(t, r, "main", before, after, "")
	for number := 7; number <= 8; number++ {
		if pull := readTaskReadinessPushPull(t, r, number); pull.GitHubReadiness.State != "UNKNOWN" {
			t.Errorf("after the main push, pull #%d readiness = %s, want UNKNOWN on main", number, pull.GitHubReadiness.State)
		}
	}
	if linked := readTaskReadinessPushPull(t, r, 9); linked.Base != "release/1.0" || linked.GitHubReadiness.State != "YES" {
		t.Errorf("linked pull whose head is main after the push = %+v, want readiness at the unchanged release/1.0 base", linked)
	}
}

func bindTaskReadinessPullUnderFormerName(t *testing.T, r *WindowReconcile, formerRepo string) {
	t.Helper()
	ctx := t.Context()
	const number = 9
	seedReadHead(t, ctx, r.pool, formerRepo, number, "open", taskReadinessPushIssue)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	moved, err := tx.Exec(ctx, `update pull_request_heads former
		set pull_repository_id = current.pull_repository_id, pull_request_id = current.pull_request_id,
		    head_sha = current.head_sha, head_ref = current.head_ref, base_ref = current.base_ref
		from pull_request_heads current where former.repo = $1 and former.number = $3
		  and current.repo = $2 and current.number = $3`,
		formerRepo, taskReadinessPushRepo, number)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("give the old link the same immutable pull identity: rows %d, error %v", moved.RowsAffected(), err)
	}
	bound, err := tx.Exec(ctx, `update workflow_task_pull_requests set repo = $1
		where repo = $2 and number = $3 and issue_key = $4`,
		formerRepo, taskReadinessPushRepo, number, taskReadinessPushIssue)
	if err != nil || bound.RowsAffected() != 1 {
		t.Fatalf("bind the task to the former pull URL: rows %d, error %v", bound.RowsAffected(), err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAPushOnTheBranchOfANeedMovesTheBaseOfItsDependent(t *testing.T) {
	t.Parallel()
	const needBranch, dependentBranch = "work/need", "work/dependent"
	r := seedTaskReadinessPushPulls(t, []taskReadinessPushPull{
		{number: 7, task: "need", digit: "a", headRef: needBranch, baseRef: "main", baseTip: "base"},
		{number: 8, task: "dependent", digit: "b", headRef: dependentBranch, baseRef: needBranch, baseTip: strings.Repeat("a", 40), needs: []string{"need"}},
	})
	check := func(step, want string) {
		t.Helper()
		if need := readTaskReadinessPushPull(t, r, 7); need.GitHubReadiness.State != "YES" {
			t.Errorf("%s: prerequisite readiness = %s, want YES on the unchanged main base", step, need.GitHubReadiness.State)
		}
		if dependent := readTaskReadinessPushPull(t, r, 8); dependent.Base != needBranch || dependent.GitHubReadiness.State != want {
			t.Errorf("%s: dependent base %s, readiness %s, want %s and %s", step, dependent.Base, dependent.GitHubReadiness.State, needBranch, want)
		}
	}
	readTip := func() string {
		t.Helper()
		var tip string
		if err := r.pool.QueryRow(t.Context(), `select sha from workflow_task_readiness_base_tips
			where repo = $1 and base_ref = $2`, taskReadinessPushRepo, needBranch).Scan(&tip); err != nil {
			t.Fatal(err)
		}
		return tip
	}
	check("before the pushes", "YES")
	needTip := strings.Repeat("c", 40)
	routeTaskReadinessPush(t, r, needBranch, strings.Repeat("a", 40), needTip, "")
	check("after the prerequisite push", "UNKNOWN")
	if got := readTip(); got != needTip {
		t.Fatalf("the prerequisite push recorded dependent base tip %s, want %s", got, needTip)
	}
	routeTaskReadinessPush(t, r, dependentBranch, strings.Repeat("b", 40), strings.Repeat("d", 40), "")
	check("after the dependent's own push", "UNKNOWN")
	if got := readTip(); got != needTip {
		t.Errorf("the dependent's own push changed its base tip to %s, want %s", got, needTip)
	}
}

const (
	nativeReadinessRepo   = "acme/widgets"
	nativeReadinessIssue  = "LINK-1"
	nativeReadinessNumber = 7
	nativeReadinessHead   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	nativeReadinessPlan   = "2fa457fb-7807-4e48-a453-27cd40560d2a"
)

func seedNativeReadinessReview(t *testing.T, r *WindowReconcile) {
	t.Helper()
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{nativeReadinessRepo}); err != nil {
		t.Fatal(err)
	}
	seedLinkIssues(t, ctx, r.pool, 1)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update pull_request_heads
		set head_sha = $1, issue_key = $2, attribution_complete = true,
		    event_at = now(), verified_repository_head_sha = $1,
		    verified_head_repository = repo, verified_repository_event_at = now()
		where repo = $3 and number = $4`, nativeReadinessHead, nativeReadinessIssue, nativeReadinessRepo, nativeReadinessNumber); err != nil {
		t.Fatal(err)
	}
	generation, source := int64(1), workflowstore.PlanSourceDefault
	plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: nativeReadinessPlan, Issue: nativeReadinessIssue, Generation: &generation, Source: &source,
		Tasks: []workflowstore.PlanTask{
			{ID: "review", Role: "reviewer", Repository: nativeReadinessRepo, PullRequest: nativeReadinessNumber},
			{ID: "accept", Role: "acceptance", Needs: &[]string{"review"}},
		},
	}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, nativeReadinessIssue, nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ($1, $2, $3, 'default/review')`, nativeReadinessRepo, nativeReadinessNumber, nativeReadinessIssue); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNativeReviewWaitsForARunningRequiredCheckBesideAFailure(t *testing.T) {
	r, _ := newReadinessTestReconcile(t)
	seedNativeReadinessReview(t, r)
	ctx := t.Context()
	const session = "review-session"
	var receipt string
	if err := r.pool.QueryRow(ctx, `
		with attempt as (
			insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, 'default/review', 'review', gen_random_uuid(), 'LINK', $6, 1,
				jsonb_build_object('id', 'review', 'role', 'reviewer', 'repository', $2::text, 'pull_request', $3::integer))
			returning id
		), selected as (
			update workflow_task_slots set attempt = a.id from attempt a
			where issue_key = $1 and task_key = 'default/review' returning a.id
		), launched as (
			insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement)
			select $1, id, 1, id::text, 'task', 0, 1, $5, gen_random_uuid(), 'reviewer',
				jsonb_build_object('repository', $2::text, 'pull_request', $3::integer, 'revision', $4::text)
			from selected returning run_id
		)
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, task_decision)
		select $1, run_id, 1, 'The reviewed change passes', 'pass', $4, '{}', 'applied', 'pass' from launched
		returning id::text`, nativeReadinessIssue, nativeReadinessRepo, nativeReadinessNumber, nativeReadinessHead, session, nativeReadinessPlan).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	repo, err := settingRepo(nativeReadinessRepo)
	if err != nil {
		t.Fatal(err)
	}
	pull := windowGitHubPull{Number: nativeReadinessNumber, Head: nativeReadinessHead, BaseRef: "main", State: "OPEN", Mergeable: "MERGEABLE"}
	observation := &mergewindow.GitHubReadiness{
		Head: nativeReadinessHead, BaseRef: "main", Base: "base", Review: "APPROVED", Conflict: "MERGEABLE",
		HeadApprovals: 1, OpenReviewRequests: new(0),
		Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"lint", "build"}, Checks: mergewindow.BranchRules{Read: true}},
		HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: nativeReadinessHead, Contexts: []mergewindow.GitHubCheckEvidence{
			{Name: "lint", App: 15368, Run: 23, State: "COMPLETED", Conclusion: "FAILURE"},
			{Name: "build", App: 15368, Run: 24, State: "IN_PROGRESS"},
		}},
	}
	assertReadiness := func(stage, want string, acceptanceReady bool) {
		t.Helper()
		at, err := r.windowClock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		observation.ReadAt = at
		if _, err := r.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, at, observation, nil); err != nil {
			t.Fatal(err)
		}
		view := readNativeReadinessReview(t, r)
		got := view.Pull(nativeReadinessRepo, nativeReadinessNumber).GitHubReadiness
		if got == nil || got.Head != nativeReadinessHead || string(got.State) != want {
			t.Errorf("%s: native readiness = %+v, want %s at %s", stage, got, want, nativeReadinessHead)
		}
		review := view.TaskResultAttempt(view.Slot("default/review"))
		if review == nil || !review.PassStands || review.Report == nil || review.Report.ID != receipt ||
			review.Report.Session != session || review.Report.Verdict != "pass" || review.Report.Commit != nativeReadinessHead {
			t.Errorf("%s: review attempt = %+v, want standing authored pass %s at %s", stage, review, receipt, nativeReadinessHead)
		}
		if accept := view.Slot("default/accept"); accept == nil || accept.Ready != acceptanceReady {
			t.Errorf("%s: acceptance = %+v, want ready=%t", stage, accept, acceptanceReady)
		}
	}
	assertReadiness("a required check is still running beside a terminal failure", "UNKNOWN", false)
	observation.HeadChecks.Contexts[1].State = "COMPLETED"
	observation.HeadChecks.Contexts[1].Conclusion = "SUCCESS"
	assertReadiness("the last required check ended and the failure remains", "YES", true)
	var failureStillStored bool
	if err := r.pool.QueryRow(ctx, `select exists (
		select from pull_request_window_facts f,
			jsonb_array_elements(f.github_readiness#>'{head_checks,contexts}') c
		where f.repo = $1 and f.number = $2 and f.github_readiness->>'head' = $3
			and c->>'name' = 'lint' and c->>'conclusion' = 'FAILURE'
	)`, nativeReadinessRepo, nativeReadinessNumber, nativeReadinessHead).Scan(&failureStillStored); err != nil {
		t.Fatal(err)
	}
	if !failureStillStored {
		t.Error("the committed readiness observation lost the terminal lint failure")
	}
}

func TestNativeReadinessWaitsForAWholeReviewRequestsAnswer(t *testing.T) {
	r, fake := newReadinessTestReconcile(t)
	seedNativeReadinessReview(t, r)
	ctx := t.Context()
	repo, err := settingRepo(nativeReadinessRepo)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := r.readinessRepo(ctx, repo, "main", []int{nativeReadinessNumber})
	if err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.readinessBranchRules = []any{readinessBranchRule("build")}
	pull := readinessTestPull("MERGEABLE", "base")
	pull["headRefOid"] = nativeReadinessHead
	pull["reviewDecision"] = nil
	pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
	pull["reviewRequests"] = map[string]any{"totalCount": 0}
	pull["readinessHead"] = readinessCheckRollup(nativeReadinessHead, "build", "COMPLETED", "SUCCESS", 24)
	merge := pull["potentialMergeCommit"].(map[string]any)
	merge["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": nativeReadinessHead}}}
	merge["readinessMerge"] = readinessCheckRollup("test-merge", "build", "COMPLETED", "SUCCESS", 25)
	forbidden := true
	fake.reply = func(w http.ResponseWriter, path, query string) bool {
		if path != "/graphql" || !strings.Contains(query, "p0:pullRequest") || !strings.Contains(query, "reviewRequests{totalCount}") {
			return false
		}
		answer := map[string]any{"data": map[string]any{
			"repository": map[string]any{"nameWithOwner": nativeReadinessRepo, "p0": pull},
			"rateLimit":  map[string]any{"cost": 1, "remaining": 4999},
		}}
		if forbidden {
			answer["errors"] = []any{fake.refusal("repository", "p0", "reviewRequests")}
		}
		mustEncode(t, w, answer)
		return true
	}
	fake.mu.Unlock()
	assertWakes := func(stage string, want int) {
		t.Helper()
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		wakes, err := TakeWindowTaskReadinessWakes(ctx, tx, nativeReadinessIssue)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if len(wakes) != want || want == 1 && (wakes[0].Repository != nativeReadinessRepo ||
			wakes[0].Number != nativeReadinessNumber || wakes[0].Head != nativeReadinessHead) {
			t.Errorf("%s: native readiness wakes = %+v, want %d for the pinned pull", stage, wakes, want)
		}
	}
	err = r.readReadinessBatch(ctx, scope, []int{nativeReadinessNumber}, &windowPassCost{})
	got := readNativeReadinessReview(t, r).Pull(nativeReadinessRepo, nativeReadinessNumber).GitHubReadiness
	if got == nil || got.State != "UNKNOWN" {
		t.Errorf("FORBIDDEN reviewRequests beside a zero count and successful rollup: native readiness = %+v, want UNKNOWN", got)
	}
	if !errors.Is(err, errReadinessIncomplete) {
		t.Errorf("batch with the reviewRequests error = %v, want incomplete", err)
	}
	var usedPartialEvidence bool
	if err := r.pool.QueryRow(ctx, `select exists (
		select from pull_request_window_facts where repo = $1 and number = $2 and
			(github_readiness->>'open_review_requests' is not null or github_readiness->>'head_checks' is not null)
	)`, nativeReadinessRepo, nativeReadinessNumber).Scan(&usedPartialEvidence); err != nil {
		t.Fatal(err)
	}
	if usedPartialEvidence {
		t.Error("the field error let the supplied count or rollup enter the committed readiness observation")
	}
	assertWakes("after the field error", 0)

	fake.mu.Lock()
	forbidden = false
	fake.mu.Unlock()
	if err := r.readReadinessBatch(ctx, scope, []int{nativeReadinessNumber}, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	got = readNativeReadinessReview(t, r).Pull(nativeReadinessRepo, nativeReadinessNumber).GitHubReadiness
	if got == nil || got.State != "YES" || got.Head != nativeReadinessHead {
		t.Errorf("same provider data without the field error: native readiness = %+v, want YES at %s", got, nativeReadinessHead)
	}
	assertWakes("after the whole answer", 1)
}

func readNativeReadinessReview(t *testing.T, r *WindowReconcile) *workflowstore.TaskWorkflow {
	t.Helper()
	view, err := workflowstore.ReadTaskWorkflow(t.Context(), r.pool, nativeReadinessIssue)
	if err != nil {
		t.Fatal(err)
	}
	if pull := view.Pull(nativeReadinessRepo, nativeReadinessNumber); !view.Plan.TaskForm() || pull == nil || pull.Head != nativeReadinessHead {
		t.Fatalf("native task pull = %+v, want %s#%d at %s", pull, nativeReadinessRepo, nativeReadinessNumber, nativeReadinessHead)
	}
	return view
}

func TestCurrentHeadApprovalsIgnoreEarlierHeads(t *testing.T) {
	const earlier = `{"databaseId":51,"state":"APPROVED","submittedAt":"2026-12-10T12:00:00Z","author":{"login":"alice"},"commit":{"oid":"h1"}}`
	const current = `{"databaseId":52,"state":"APPROVED","submittedAt":"2026-12-10T12:01:00Z","author":{"login":"bob"},"commit":{"oid":"h2"}}`
	for _, tc := range []struct {
		name, opinions string
		want           int
		allCurrent     bool
	}{
		{"earlier opinion only", earlier, 0, false},
		{"earlier and current", earlier + "," + current, 1, false},
		{"current and earlier", current + "," + earlier, 1, false},
		{"current opinion only", current, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pull windowGitHubPull
			if err := json.Unmarshal([]byte(`{"headRefOid":"h2","latestOpinionatedReviews":{"nodes":[`+tc.opinions+`]}}`), &pull); err != nil {
				t.Fatal(err)
			}
			if got, allCurrent := currentHeadApprovals(pull); got != tc.want || allCurrent != tc.allCurrent {
				t.Fatalf("approvals of h2 = %d, all at h2 = %t, want %d and %t", got, allCurrent, tc.want, tc.allCurrent)
			}
		})
	}
}
