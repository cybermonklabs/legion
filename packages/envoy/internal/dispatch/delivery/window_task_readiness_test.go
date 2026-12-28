package delivery

import (
	"encoding/json"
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
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	const repository, issue = "acme/widgets", "LINK-1"
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{repository}); err != nil {
		t.Fatal(err)
	}
	seedLinkIssues(t, ctx, r.pool, 1)
	pulls := []struct {
		number                              int
		task, digit, branch, base, newState string
	}{
		{7, "first", "a", "main", "base", "UNKNOWN"},
		{8, "second", "b", "main", "base", "UNKNOWN"},
		{9, "release", "c", "release/1.0", "release-tip", "YES"},
	}
	var tasks []workflowstore.PlanTask
	for _, pull := range pulls {
		tasks = append(tasks, workflowstore.PlanTask{ID: pull.task, Role: "implementer"})
		seedReadHead(t, ctx, r.pool, repository, pull.number, "open", issue)
		head := strings.Repeat(pull.digit, 40)
		if _, err := r.pool.Exec(ctx, `update pull_request_heads
			set base_ref = $3, head_sha = $4, verified_repository_head_sha = $4,
			    verified_head_repository = repo, verified_repository_event_at = now(), event_at = now()
			where repo = $1 and number = $2`, repository, pull.number, pull.branch, head); err != nil {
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
		ID: "f515dcaf-6e70-4b49-91f8-fd014db0bdea", Issue: issue, Generation: &generation, Source: &source, Tasks: tasks,
	}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := workflowstore.SyncTaskPlan(ctx, tx, issue, nil, &plan, nil); err != nil {
		t.Fatal(err)
	}
	for _, pull := range pulls {
		if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			values ($1, $2, $3, $4)`, repository, pull.number, issue, "default/"+pull.task); err != nil {
			t.Fatal(err)
		}
		if _, err := recordWindowTaskBase(ctx, tx, repository, pull.branch, pull.base, windowTestStart); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select repo, number, head_sha, jsonb_build_object('head', head_sha, 'base_ref', base_ref, 'base', $3::text,
				'conflict', 'MERGEABLE', 'review', 'NONE', 'open_review_requests', 0,
				'rules', jsonb_build_object('ref', base_ref, 'reviews', '{}'::jsonb, 'checks', '{"read":true}'::jsonb))
			from pull_request_heads where repo = $1 and number = $2
			on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
			repository, pull.number, pull.base); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(afterPush bool) {
		t.Helper()
		snapshot, err := workflowstore.ReadTaskWorkflow(ctx, r.pool, issue)
		if err != nil {
			t.Fatal(err)
		}
		for _, pull := range pulls {
			want := "YES"
			if afterPush {
				want = pull.newState
			}
			p := snapshot.Pull(repository, pull.number)
			if p == nil || p.State != "open" || p.Head != strings.Repeat(pull.digit, 40) || p.GitHubReadiness == nil {
				t.Fatalf("after push: %t, pull #%d = %+v, want the verified open pull", afterPush, pull.number, p)
			}
			if got := p.GitHubReadiness.State; got != want {
				t.Errorf("after push: %t, pull #%d readiness = %s, want %s", afterPush, pull.number, got, want)
			}
		}
	}
	check(false)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{repository}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	push := windowBodyEnvelope(t, "task-base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))
	if _, err := in.route(ctx, nil, push); err != nil {
		t.Fatal(err)
	}
	check(true)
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
