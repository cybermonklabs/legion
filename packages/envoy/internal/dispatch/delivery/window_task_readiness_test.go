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
	read(t, oldHead)
	repo, err := settingRepo(repository)
	if err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, head, review string, at time.Time) {
		t.Helper()
		pull := windowGitHubPull{Number: number, Head: head, BaseRef: "main", State: "OPEN", Mergeable: "MERGEABLE"}
		observation := &mergewindow.GitHubReadiness{Head: head, BaseRef: "main", Base: "base", Review: review, Conflict: "MERGEABLE", ReadAt: at}
		if _, err := r.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, at, observation, nil); err != nil {
			t.Fatal(err)
		}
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

	commitObservation := func(t *testing.T, n int, observation mergewindow.GitHubReadiness) {
		t.Helper()
		pull := windowGitHubPull{Number: n, Head: observation.Head, BaseRef: observation.BaseRef, State: "OPEN", Mergeable: "MERGEABLE"}
		if _, err := r.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: repo, trunk: "main"}, pull, observation.ReadAt, &observation, nil); err != nil {
			t.Fatal(err)
		}
	}
	requireState := func(t *testing.T, want string) {
		t.Helper()
		if got := read(t, currentHead).GitHubReadiness; got == nil || got.State != want {
			t.Errorf("native readiness = %+v, want %s", got, want)
		}
	}
	t.Run("none_requires_verified_policy", func(t *testing.T) {
		observation := mergewindow.GitHubReadiness{
			Head: currentHead, BaseRef: "main", Base: "base", Review: "NONE",
			Conflict: "MERGEABLE", ReadAt: windowTestStart.Add(4 * time.Second),
		}
		commitObservation(t, number, observation)
		requireState(t, "UNKNOWN")
		observation.Rules = &mergewindow.GitHubReadinessRules{
			Ref: "main", Checks: mergewindow.BranchRules{Read: true}, ReadAt: observation.ReadAt,
		}
		commitObservation(t, number, observation)
		requireState(t, "YES")
		setHead(oldHead)
		if got := read(t, oldHead).GitHubReadiness; got == nil || got.State != "STALE" {
			t.Errorf("old NONE observation = %+v, want STALE", got)
		}
		setHead(currentHead)
		observation.Rules.Reviews.Approvals = 1
		commitObservation(t, number, observation)
		requireState(t, "UNKNOWN")
	})
	t.Run("stale_non_default_base", func(t *testing.T) {
		if _, err := r.pool.Exec(ctx, `update pull_request_heads set base_ref = 'release' where repo = $1 and number = $2`, repository, number); err != nil {
			t.Fatal(err)
		}
		at := windowTestStart.Add(5 * time.Second)
		old := mergewindow.GitHubReadiness{
			Head: currentHead, BaseRef: "release", Base: "old-release", Review: "APPROVED", Conflict: "MERGEABLE", ReadAt: at,
		}
		commitObservation(t, number, old)
		requireState(t, "YES")
		newer := old
		newer.Base, newer.ReadAt = "new-release", at.Add(time.Second)
		commitObservation(t, number+1, newer)
		requireState(t, "UNKNOWN")
		commitObservation(t, number, newer)
		requireState(t, "YES")
		if _, err := r.pool.Exec(ctx, `update pull_request_heads set base_ref = 'main' where repo = $1 and number = $2`, repository, number); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("review_invalidation_owes_a_wake", func(t *testing.T) {
		write(t, currentHead, "APPROVED", windowTestStart.Add(7*time.Second))
		requireState(t, "YES")
		settle, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer settle.Rollback(ctx)
		if wakes, err := TakeWindowTaskReadinessWakes(ctx, settle, issue); err != nil || len(wakes) != 1 {
			t.Fatalf("approval wake = %+v, %v, want one wake", wakes, err)
		}
		if err := settle.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		in := &Intake{pool: r.pool, attributor: windowAttributor(), windowRepos: []string{repository}, heldDurable: heldDurable{tuning: tuningFor(t)}}
		dismissed := windowReviewBody(number, 701, "alice", "dismissed", currentHead, currentHead, "2026-09-03T12:00:00Z")
		dismissed["action"] = "dismissed"
		if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "window-task-review-dismissed", "pr.7.review", "pull_request_review", dismissed)); err != nil {
			t.Fatal(err)
		}
		requireState(t, "UNKNOWN")
		var pending bool
		if err := r.pool.QueryRow(ctx, `select pending from workflow_task_github_readiness_owed where issue_key = $1`, issue).Scan(&pending); err != nil || !pending {
			t.Errorf("wake after the committed dismissal = %t, %v, want pending", pending, err)
		}
	})
}
