package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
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
	repositoryID, pullID := testRepositoryID(repository), testPullRequestID(repository, number)
	oldHead, currentHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	setHead := func(head string) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `update pull_request_heads
			set head_sha = $1, issue_key = $2, attribution_complete = true,
			    event_at = now(), verified_repository_head_sha = $1,
			    verified_head_repository = repo, verified_repository_event_at = now(),
			    pull_repository_id = $5, pull_request_id = $6,
			    verified_repository_pull_repository_id = $5,
			    verified_repository_pull_request_id = $6
			where repo = $3 and number = $4`, head, issue, repository, number, repositoryID, pullID); err != nil {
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
	if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
		values ($1, $2, $3, 'default/work', $4, $5)`, repository, number, issue, repositoryID, pullID); err != nil {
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
	t.Run("proof supplied by another pull ID leaves the bound head unavailable", func(t *testing.T) {
		defer setHead(oldHead)
		if _, err := r.pool.Exec(ctx, `update pull_request_heads
			set verified_repository_pull_request_id = $3
			where repo = $1 and number = $2`, repository, number, pullID+1); err != nil {
			t.Fatal(err)
		}
		read(t, "")
	})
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
			RepositoryID: repositoryID, PullID: pullID, ReadAt: at, Rules: rules, HeadApprovals: approvals, OpenReviewRequests: new(0)}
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
	t.Run("a push to the default branch and a sweep that reads the same commit both commit", func(t *testing.T) {
		if _, err := r.pool.Exec(ctx, `update workflow_task_github_readiness_owed set pending = false where issue_key = $1`, issue); err != nil {
			t.Fatal(err)
		}
		var sweep, push error
		var both sync.WaitGroup
		both.Go(func() {
			sweep = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
				moved, err := RecordTaskBaseTip(ctx, tx, repository, "main", "new-tip", time.Now())
				if err != nil || !moved {
					return err
				}
				return oweWindowTaskReadiness(ctx, tx, repository, 0, "main")
			})
		})
		both.Go(func() {
			push = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `update merge_window_repositories
					set base_sha = 'new-tip', base_moved_at = clock_timestamp() where repo = $1`, repository); err != nil {
					return err
				}
				return advanceWindowTaskBase(ctx, tx, repository, "main", "base", "new-tip", nil, false)
			})
		})
		both.Wait()
		if sweep != nil || push != nil {
			t.Fatalf("the sweep ended with %v and the push with %v, want both committed", sweep, push)
		}
		var pending bool
		if err := r.pool.QueryRow(ctx, `select pending from workflow_task_github_readiness_owed where issue_key = $1`, issue).Scan(&pending); err != nil || !pending {
			t.Errorf("wake after the committed base change = %t, %v, want pending", pending, err)
		}
	})
}

func TestARecordedTipMovesOnlyWhenItsCommitChanges(t *testing.T) {
	t.Parallel()
	database, ctx := storetest.Open(t), t.Context()
	record := func(sha string, at time.Time) bool {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		moved, err := RecordTaskBaseTip(ctx, tx, "acme/tips", "main", sha, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return moved
	}
	for _, step := range []struct {
		name, sha string
		after     time.Duration
		moved     bool
		held      string
		heldAfter time.Duration
	}{
		{name: "the first tip", sha: "one", after: time.Minute, moved: true, held: "one", heldAfter: time.Minute},
		{name: "the same tip, read later", sha: "one", after: 2 * time.Minute, held: "one", heldAfter: 2 * time.Minute},
		{name: "another tip, read earlier", sha: "two", after: time.Minute, held: "one", heldAfter: 2 * time.Minute},
		{name: "another tip, read at the same time", sha: "two", after: 2 * time.Minute, held: "one", heldAfter: 2 * time.Minute},
		{name: "another tip, read later", sha: "two", after: 3 * time.Minute, moved: true, held: "two", heldAfter: 3 * time.Minute},
	} {
		moved := record(step.sha, windowTestStart.Add(step.after))
		var held string
		var at time.Time
		if err := database.Pool.QueryRow(ctx, `select sha, observed_at from workflow_task_readiness_base_tips
			where repo = 'acme/tips' and base_ref = 'main'`).Scan(&held, &at); err != nil {
			t.Fatal(err)
		}
		if moved != step.moved || held != step.held || !at.Equal(windowTestStart.Add(step.heldAfter)) {
			t.Errorf("%s: moved=%t and the row holds %s of %s, want moved=%t and %s of %s", step.name,
				moved, held, at, step.moved, step.held, windowTestStart.Add(step.heldAfter))
		}
	}
}

// TestAPushAfterALostOneLeavesTheTipUnknown applies each push long after GitHub got it, as a build does
// that comes back to waiting events.
func TestAPushAfterALostOneLeavesTheTipUnknown(t *testing.T) {
	t.Parallel()
	database, ctx := storetest.Open(t), t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into workflow_task_readiness_repositories (repo) values ('acme/tips')`); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-time.Hour)
	for _, step := range []struct {
		name, before, after string
		minute              int
		held                string
	}{
		{name: "the first push", before: "one", after: "two", minute: 1, held: "two, pushed two"},
		{name: "a push after a lost one", before: "three", after: "four", minute: 3, held: "not known, pushed four"},
		{name: "the lost push, late", before: "two", after: "three", minute: 2, held: "not known, pushed four"},
		{name: "a push from the last one", before: "four", after: "five", minute: 4, held: "not known, pushed five"},
		{name: "the same push again", before: "four", after: "five", minute: 4, held: "not known, pushed five"},
		{name: "a push from before it", before: "one", after: "two", minute: 1, held: "not known, pushed five"},
	} {
		at := start.Add(time.Duration(step.minute) * time.Minute)
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return advanceWindowTaskBase(ctx, tx, "acme/tips", "main", step.before, step.after, &at, false)
		}); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select coalesce(sha, 'not known') || ', pushed ' || pushed_sha from workflow_task_readiness_base_tips
			where repo = 'acme/tips' and base_ref = 'main'`).Scan(&held); err != nil || held != step.held {
			t.Errorf("after %s the newest commit is %q (%v), want %q", step.name, held, err, step.held)
		}
	}
}

// TestTheNewestCommitHoldsBesideTheOlderBuild writes the newest commit with the statements of this build and with those
// of the release before, which name neither the commit nor the time of a move. That release stores a push at
// clock_timestamp() and an answer of GitHub at the moment when its read began: only so the database can tell the two apart.
func TestTheNewestCommitHoldsBesideTheOlderBuild(t *testing.T) {
	t.Parallel()
	const (
		olderAnswer = `update workflow_task_readiness_base_tips set sha = $2, observed_at = statement_timestamp()
			where repo = $1 and base_ref = 'main' and observed_at < statement_timestamp()`
		olderPush = `insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at) values ($1, 'main', $3, clock_timestamp())
			on conflict (repo, base_ref) do update set sha = case when held.sha = $2 then excluded.sha end, observed_at = excluded.observed_at
			where held.sha is distinct from excluded.sha`
		olderWindowPush = `update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp() where repo = $1 and base_sha = $2`
		olderWindowPass = `update merge_window_repositories set base_sha = $3, read_at = statement_timestamp() where repo = $1 and base_sha = $2`
		minutePasses    = `update workflow_task_readiness_base_tips set observed_at = observed_at - interval '2 minutes', pushed_at = pushed_at - interval '2 minutes' where repo = $1`
	)
	database, ctx := storetest.Open(t), t.Context()
	type write func(repo string) error
	sql := func(statement string, arguments ...any) write {
		return func(repo string) error {
			_, err := database.Pool.Exec(ctx, statement, append([]any{repo}, arguments...)...)
			return err
		}
	}
	pushes := func(before, after string, at time.Time, rewritten bool) write {
		return func(repo string) error {
			return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return advanceWindowTaskBase(ctx, tx, repo, "main", before, after, &at, rewritten)
			})
		}
	}
	pushAt := func(before, after string, at time.Time) write { return pushes(before, after, at, false) }
	push := func(before, after string, age time.Duration) write {
		return func(repo string) error {
			return pushAt(before, after, time.Now().Add(-age).Truncate(time.Second))(repo)
		}
	}
	second := time.Now().Truncate(time.Second)
	compared := func(sha, aheadOf string, wentBack bool) write {
		return func(repo string) error {
			return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := recordBaseTip(ctx, tx, repo, "main", sha, aheadOf, wentBack, time.Now())
				return err
			})
		}
	}
	answer := func(sha, aheadOf string) write { return compared(sha, aheadOf, false) }
	for index, row := range []struct {
		name   string
		writes []write
		want   string
	}{
		{"an answer from before a push", []write{push("c1", "c2", 0), answer("c1", "")}, "c2"},
		{"an answer that is ahead of the push, then the push's own commit", []write{push("c1", "c2", 0), answer("c3", "c2"), answer("c2", "")}, "c3"},
		{"an answer that is ahead where no push came yet, then one from before it", []write{answer("c3", "c1"), answer("c2", "")}, "c3"},
		{"a lost push in the second of the answer before it", []write{answer("c2", ""), push("c3", "c4", 0)}, "not known"},
		{"two pushes of one second in order", []write{pushAt("c1", "c2", second), pushAt("c2", "c3", second), answer("c2", "")}, "c3"},
		{"an answer that is ahead, then a push from it in the same second", []write{answer("c2", "c1"), push("c2", "c3", 0)}, "c3"},
		{"an answer that nobody compared, then a push from it in the same second", []write{answer("c2", ""), push("c2", "c3", 0)}, "c3"},
		{"a push in the second in which the branch went back to where it begins",
			[]write{pushes("c1", "c0", second, true), pushAt("c0", "c1", second)}, "not known"},
		{"two pushes of one second in the wrong order, then an answer from between them",
			[]write{pushAt("c2", "c3", second), pushAt("c1", "c2", second), answer("c2", "")}, "not known"},
		{"the same, and an answer a minute later",
			[]write{pushAt("c2", "c3", second), pushAt("c1", "c2", second), sql(minutePasses), answer("c3", "")}, "c3"},
		{"a push back to the commit of the push before a lost one, then an answer from between them",
			[]write{pushAt("c1", "c2", second.Add(-2*time.Minute)), pushAt("c3", "c2", second), answer("c3", "")}, "c2"},
		{"the older build's answer from before a push", []write{push("c1", "c2", 0), sql(olderAnswer, "c1")}, "c2"},
		{"the older build's answer of the commit that was pushed", []write{push("c2", "c3", 0), sql(olderAnswer, "c3")}, "c3"},
		{"the older build's answer a minute after a push", []write{push("c1", "c2", 0), sql(minutePasses), sql(olderAnswer, "c3")}, "c3"},
		{"the older build's answers where no push came yet", []write{sql(olderAnswer, "c3"), sql(olderAnswer, "c2")}, "c3"},
		{"the older build's next answer, a minute later", []write{sql(olderAnswer, "c2"), sql(minutePasses), sql(olderAnswer, "c3")}, "c3"},
		{"an answer from before a push back to an earlier commit, which descends from that commit",
			[]write{pushes("c1", "c0", second, true), answer("c1", "c0")}, "not known"},
		{"the same, and a minute later an answer that nobody compared",
			[]write{pushes("c1", "c0", second, true), answer("c1", "c0"), sql(minutePasses), answer("c0", "")}, "c0"},
		{"the same within the minute", []write{pushes("c1", "c0", second, true), answer("c1", "c0"), answer("c0", "")}, "not known"},
		{"an answer that is ahead of the one that took the branch back", []write{compared("c0", "", true), answer("c1", "c0")}, "not known"},
		{"a push that comes after the one that took the branch back", []write{pushes("c1", "c0", second, true), pushAt("c0", "c1", second.Add(-time.Minute/2))}, "not known"},
		{"the push back to the commit that an answer named before it, then an answer from before that push",
			[]write{answer("c0", ""), pushes("c1", "c0", second.Add(-time.Second), true), answer("c1", "c0")}, "not known"},
		{"an answer that nobody compared, then one that is ahead of it", []write{answer("c2", ""), answer("c3", "c2")}, "c3"},
		{"the same after the older build's answer", []write{sql(olderAnswer, "c2"), answer("c3", "c2")}, "c3"},
		{"the same after a push that the older build took", []write{sql(olderPush, "c1", "c2"), answer("c3", "c2")}, "not known"},
		{"a push back in the second of the push that it follows, then an answer from between them",
			[]write{pushAt("c1", "c2", second), pushes("c3", "c2", second, true), answer("c3", "c2")}, "not known"},
		{"a push back that the older build took first, then an answer from before it",
			[]write{sql(olderPush, "c1", "c0"), pushes("c1", "c0", second, true), answer("c1", "c0")}, "not known"},
		{"a push that comes after the one that took the branch back, then the push after both and an answer",
			[]write{pushes("c1", "c0", second.Add(-2*time.Minute), true), pushAt("c0", "c1", second.Add(-3*time.Minute)), pushAt("c0", "c2", second), answer("c2", "")}, "c2"},
		{"an answer of the recorded commit, then a push from more than a minute before it",
			[]write{answer("c1", ""), pushAt("c1", "c2", second.Add(-2*time.Minute))}, "not known"},
		{"the same with the older build's answer", []write{sql(olderAnswer, "c1"), pushAt("c1", "c2", second.Add(-2*time.Minute))}, "not known"},
		{"the same with the older build's window", []write{sql(olderWindowPass, "c1", "c1"), pushAt("c1", "c2", second.Add(-2*time.Minute))}, "not known"},
		{"a lost force push where no push came yet, then an answer from before it", []write{answer("d2", ""), answer("c1", "")}, "d2"},
		{"a push from before an answer that missed it", []write{answer("c1", ""), pushAt("c2", "c3", second.Add(-time.Second))}, "not known"},
		{"the older build's answer of the last push after a lost one, then a push from more than a minute before it",
			[]write{push("c2", "c3", 0), sql(minutePasses), sql(olderAnswer, "c3"), push("c3", "c4", 90*time.Second)}, "not known"},
		{"the same with the older build's window",
			[]write{push("c2", "c3", 0), sql(minutePasses), sql(olderWindowPass, "c1", "c3"), push("c3", "c4", 90*time.Second)}, "not known"},
		{"two pushes from before an answer that already knows both",
			[]write{answer("c3", ""), pushAt("c1", "c2", second.Add(-20*time.Second)), pushAt("c2", "c3", second.Add(-10*time.Second))}, "c3"},
		{"two pushes that the older build takes", []write{sql(olderPush, "c1", "c2"), sql(olderPush, "c2", "c3")}, "c3"},
		{"an answer from before a push that the older build took", []write{sql(olderPush, "c1", "c2"), answer("c1", ""), sql(olderAnswer, "c1")}, "c2"},
		{"an answer from before a lost push, where the older build took the next one",
			[]write{push("c1", "c2", 0), sql(olderPush, "c3", "c4"), answer("c2", ""), sql(olderAnswer, "c2")}, "not known"},
		{"an answer from before the older build's push, where the commit was not known",
			[]write{push("c2", "c3", 0), sql(olderPush, "c3", "c4"), answer("c3", ""), sql(olderAnswer, "c3")}, "not known"},
		{"a push that comes again after the older build took the next one, then an answer from between them",
			[]write{sql(olderPush, "c1", "c2"), push("c0", "c1", 2*time.Minute), answer("c1", "")}, "not known"},
		{"an older push that follows a lost one, after the older build took a waiting one",
			[]write{sql(olderPush, "c1", "c2"), push("c3", "c4", 2*time.Minute)}, "not known"},
		{"the same, where the older build's window took it", []write{sql(olderWindowPush, "c1", "c2"), push("c3", "c4", 2*time.Minute)}, "not known"},
		{"a push that the older build's window takes after this build took the next one", []write{push("c2", "c3", 0), sql(olderWindowPush, "c1", "c2")}, "not known"},
		{"a push that the older build's window takes after an answer that is ahead of it", []write{answer("c3", ""), sql(olderWindowPush, "c1", "c2")}, "c3"},
		{"the older build's window reads a commit ahead of the one it took", []write{sql(olderWindowPush, "c1", "c2"), sql(minutePasses), sql(olderWindowPass, "c2", "c3")}, "c3"},
		{"the older build's window reads the commit from before its push", []write{sql(olderWindowPush, "c1", "c2"), sql(olderWindowPass, "c2", "c1")}, "c2"},
		{"the push after one that the older build took late", []write{sql(olderPush, "c1", "c2"), push("c2", "c3", 2*time.Minute)}, "c3"},
		{"an answer that is ahead of a push that the older build took, a minute later",
			[]write{sql(olderPush, "c1", "c2"), sql(minutePasses), answer("c3", "c2")}, "c3"},
		{"the older build's window keeps the commit of a waiting push, where this build took the next one",
			[]write{push("c2", "c3", 2*time.Minute), sql(olderWindowPush, "c1", "c2"), sql(olderWindowPass, "c2", "c2")}, "not known"},
		{"the older build's window reads a commit that two pushes left behind",
			[]write{push("c1", "c2", 0), push("c2", "c3", 0), sql(olderWindowPass, "c1", "c2")}, "c3"},
	} {
		repo := fmt.Sprintf("acme/tips-%d", index)
		if err := sql(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', 'c1', '{}', clock_timestamp() - interval '1 hour')`)(repo); err != nil {
			t.Fatal(err)
		}
		for step, write := range row.writes {
			if err := write(repo); err != nil {
				t.Fatalf("%s: step %d: %v", row.name, step+1, err)
			}
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select coalesce(sha, 'not known') from workflow_task_readiness_base_tips where repo = $1`, repo).Scan(&held); err != nil || held != row.want {
			t.Errorf("%s: the newest commit is %q (%v), want %q", row.name, held, err, row.want)
		}
	}
}

// TestEachAnswerCountsWhereNoPushComes asks GitHub two times within a minute for a repository outside the merge window,
// whose pushes Dispatch does not store: a gate judges there by the commit that it just read.
func TestEachAnswerCountsWhereNoPushComes(t *testing.T) {
	t.Parallel()
	database, ctx := storetest.Open(t), t.Context()
	now := time.Now()
	for index, sha := range []string{"c1", "c2", "c3"} {
		moved := false
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) (err error) {
			moved, err = RecordTaskBaseTip(ctx, tx, "acme/outside", "main", sha, now.Add(time.Duration(index-3)*10*time.Second))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select sha from workflow_task_readiness_base_tips where repo = 'acme/outside'`).Scan(&held); err != nil || held != sha || !moved {
			t.Errorf("after the answer %s the newest commit is %q (%v), moved %t, want the answer and true", sha, held, err, moved)
		}
	}
}

func TestASweepWaitsForTheSweepThatReadTheTipBeforeIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		held  bool
		first time.Duration
		moved bool
	}{
		{name: "the first sweep records the first tip", moved: true},
		{name: "the first sweep reads the held tip at the same time again", held: true},
		{name: "the first sweep reads the held tip at an earlier time", held: true, first: -time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			database, ctx := storetest.Open(t), testwait.Context(t)
			begin := func() pgx.Tx {
				t.Helper()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				return tx
			}
			if test.held {
				tx := begin()
				if _, err := RecordTaskBaseTip(ctx, tx, "acme/tips", "main", "one", windowTestStart); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			first, second := begin(), begin()
			if moved, err := RecordTaskBaseTip(ctx, first, "acme/tips", "main", "one", windowTestStart.Add(test.first)); err != nil || moved != test.moved {
				t.Fatalf("the first sweep: moved=%t, %v, want moved=%t", moved, err, test.moved)
			}
			type answer struct {
				moved bool
				err   error
			}
			answered := make(chan answer, 1)
			go func() {
				moved, err := RecordTaskBaseTip(ctx, second, "acme/tips", "main", "two", windowTestStart.Add(time.Minute))
				answered <- answer{moved, err}
			}()
			testwait.UntilBeforeAnswer(t, "the second sweep to queue behind the first", "the second sweep", answered, func() (int, bool) {
				waiting, err := storetest.LockWaiters(ctx, first)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting == 1
			})
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the second sweep to answer", answered); got.err != nil || !got.moved {
				t.Fatalf("the second sweep: %+v, want a move to its tip", got)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var sha string
			var at time.Time
			if err := database.Pool.QueryRow(ctx, `select sha, observed_at from workflow_task_readiness_base_tips
				where repo = 'acme/tips' and base_ref = 'main'`).Scan(&sha, &at); err != nil || sha != "two" || !at.Equal(windowTestStart.Add(time.Minute)) {
				t.Errorf("the tip is %s of %s, %v, want the second sweep's", sha, at, err)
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

// TestARenameLandsBesideAPushThatFollowsALostOne holds a push that owes one pull request its readiness
// and owes each other one at its commit, while a rename of the default branch owes all of them.
func TestARenameLandsBesideAPushThatFollowsALostOne(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := seedTaskReadinessPushPulls(t, []taskReadinessPushPull{
		{number: 7, task: "first", digit: "a", baseRef: "main", baseTip: "base"},
		{number: 8, task: "second", digit: "b", baseRef: "main", baseTip: "base"},
	})
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = null where number = 7`); err != nil {
		t.Fatal(err)
	}
	push, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer push.Rollback(context.WithoutCancel(ctx))
	if err := invalidateWindowReadiness(ctx, push, windowSource{repo: taskReadinessPushRepo, p: map[string]string{
		"kind": "push", "ref": "refs/heads/main", "before": "base-2", "after": "base-3",
	}}); err != nil {
		t.Fatal(err)
	}
	renamed := make(chan error, 1)
	go func() {
		renamed <- recordRepositoryBranch(ctx, r.pool, nil, taskReadinessPushRepo, "trunk", time.Now().Add(time.Hour))
	}()
	testwait.UntilBeforeAnswer(t, "the rename to wait for the push", "the rename", renamed, func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, push)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	if err := push.Commit(ctx); err != nil {
		t.Errorf("the push beside the rename: %v", err)
	}
	if err := testwait.Receive(t, "the rename to end", renamed); err != nil {
		t.Errorf("the rename beside the push: %v", err)
	}
}

// A ruleset change can change what each pull request of the repository needs, on any branch the
// ruleset targets, and its delivery carries no rules. So the wake drops the rules each pull
// request's GitHub facts were read under: a workflow task's readiness of each turns UNKNOWN until a
// readiness read under the rules GitHub applies now, and each task owes a new readiness answer.
//
// Fails where the wake leaves the facts' rules, so a task reads YES under rules that may require
// more, or where it owes no task a new answer.
func TestARulesetWakeMarksEveryTaskPullRequestOfItsRepositoryUnknown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pulls := []taskReadinessPushPull{
		{number: 7, task: "main", digit: "a", baseRef: "main", baseTip: "base"},
		{number: 8, task: "release", digit: "b", baseRef: "release/1.0", baseTip: "release-tip"},
	}
	r := seedTaskReadinessPushPulls(t, pulls)
	for _, entry := range pulls {
		if got := readTaskReadinessPushPull(t, r, entry.number).GitHubReadiness.State; got != "YES" {
			t.Fatalf("before the ruleset change, pull #%d readiness = %s, want YES", entry.number, got)
		}
	}
	if _, err := r.pool.Exec(ctx, `update workflow_task_github_readiness_owed set pending = false
		where repository = $1`, taskReadinessPushRepo); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{taskReadinessPushRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	wake := readinessDelivery(t, "repository_ruleset", map[string]any{"action": "edited",
		"repository_ruleset": map[string]any{"id": 71, "target": "branch"},
		"repository":         map[string]any{"full_name": taskReadinessPushRepo, "name": "widgets", "owner": map[string]any{"login": "acme"}}})
	if _, err := in.route(ctx, nil, wake); err != nil {
		t.Fatal(err)
	}
	for _, entry := range pulls {
		if got := readTaskReadinessPushPull(t, r, entry.number).GitHubReadiness.State; got != "UNKNOWN" {
			t.Errorf("after the ruleset change, pull #%d readiness = %s, want UNKNOWN", entry.number, got)
		}
	}
	var owed int
	if err := r.pool.QueryRow(ctx, `select count(*) from workflow_task_github_readiness_owed
		where repository = $1 and pending`, taskReadinessPushRepo).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed != len(pulls) {
		t.Errorf("after the ruleset change %d task readiness answers are owed, want %d", owed, len(pulls))
	}
}

// A ruleset change can change GitHub's review decision too: the rule that required a review may be
// gone. So the wake drops the review decision with the rules, and a task whose pull request GitHub
// held for a review reads UNKNOWN, not NO, until a readiness read under the rules GitHub applies
// now.
//
// Fails where the wake keeps a review decision of REVIEW_REQUIRED or CHANGES_REQUESTED, so the task
// reads NO under rules that may no longer require the review.
func TestARulesetWakeTurnsATaskHeldForAReviewUnknown(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()
			r := seedTaskReadinessPushPulls(t, []taskReadinessPushPull{{number: 7, task: "main", digit: "a", baseRef: "main", baseTip: "base"}})
			if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts
				set github_readiness = jsonb_set(github_readiness, '{review}', to_jsonb($2::text))
				where repo = $1 and number = 7`, taskReadinessPushRepo, decision); err != nil {
				t.Fatal(err)
			}
			if got := readTaskReadinessPushPull(t, r, 7).GitHubReadiness.State; got != "NO" {
				t.Fatalf("setup: with GitHub's review decision %s the task's readiness = %s, want NO", decision, got)
			}
			deliverRulesetWake(t, r)
			if got := readTaskReadinessPushPull(t, r, 7).GitHubReadiness.State; got != "UNKNOWN" {
				t.Fatalf("after the ruleset change the task held for a review (%s) reads %s, want UNKNOWN", decision, got)
			}
		})
	}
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
	r, _ := seedTaskReadinessPulls(t, pulls)
	return r
}

func seedTaskReadinessPulls(t *testing.T, pulls []taskReadinessPushPull) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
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
			    verified_repository_event_at = now(), event_at = now(),
			    verified_repository_pull_repository_id = pull_repository_id,
			    verified_repository_pull_request_id = pull_request_id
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
		if _, err := RecordTaskBaseTip(ctx, tx, taskReadinessPushRepo, pull.baseRef, pull.baseTip, windowTestStart); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select repo, number, head_sha, jsonb_build_object('head', head_sha, 'base_ref', base_ref, 'base', $3::text,
				'repository_id', pull_repository_id, 'pull_id', pull_request_id, 'read_at', now(),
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
	return r, fake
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

// TestAPushToTheFormerDefaultBranchOwesItsPullRequests pushes to the branch that the window still follows after another
// reader learned the new name of the default branch.
func TestAPushToTheFormerDefaultBranchOwesItsPullRequests(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, after, want string }{
		{"a new commit", "base-2", "base-2, followed base-2"},
		{"a deletion", strings.Repeat("0", 40), "not known, followed base"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := seedTaskReadinessPushPulls(t, []taskReadinessPushPull{{number: 7, task: "first", digit: "a", baseRef: "main", baseTip: "base"}})
			if err := recordRepositoryBranch(ctx, r.pool, nil, taskReadinessPushRepo, "trunk", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `update workflow_task_github_readiness_owed set pending = false`); err != nil {
				t.Fatal(err)
			}
			routeTaskReadinessPush(t, r, "main", "base", row.after, "")
			var got string
			var owed bool
			if err := r.pool.QueryRow(ctx, `select coalesce(t.sha, 'not known') || ', followed ' || w.followed_commit,
					exists (select from workflow_task_github_readiness_owed o where o.repository = w.repo and o.number = 7 and o.pending)
				from merge_window_repositories w join workflow_task_readiness_base_tips t on t.repo = w.repo and t.base_ref = 'main'
				where w.repo = $1`, taskReadinessPushRepo).Scan(&got, &owed); err != nil || got != row.want || !owed {
				t.Errorf("after the push the newest commit is %s, and the readiness of pull request 7 is owed: %t (%v); want %s and true", got, owed, err, row.want)
			}
		})
	}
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
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set base_sha = $2, base_moved_at = clock_timestamp()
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

// GitHub keeps an approval at an earlier commit, a merge of main into the branch included, until it
// dismisses it, unless the base's rules want an approval after the last push. Readiness counts as
// GitHub does where the rules were read and do not want that, and GitHub said no classic branch
// protection applies, as its review settings are unreadable; otherwise only an approval at the head
// counts. A dismissed approval never counts.
func TestReadinessApprovalsCountWhatGitHubKeeps(t *testing.T) {
	t.Parallel()
	const earlier = `{"id":"review-51","databaseId":51,"state":"APPROVED","submittedAt":"2026-12-10T12:00:00Z","author":{"login":"alice"},"commit":{"oid":"h1"}}`
	const current = `{"id":"review-52","databaseId":52,"state":"APPROVED","submittedAt":"2026-12-10T12:01:00Z","author":{"login":"bob"},"commit":{"oid":"h2"}}`
	const dismissed = `{"id":"review-53","databaseId":53,"state":"DISMISSED","submittedAt":"2026-12-10T12:02:00Z","author":{"login":"carol"},"commit":{"oid":"h1"}}`
	kept := &mergewindow.GitHubReadinessRules{Ref: "main", Reviews: mergewindow.ReviewRules{Approvals: 1}}
	lastPush := &mergewindow.GitHubReadinessRules{Ref: "main", Reviews: mergewindow.ReviewRules{Approvals: 1, LastPushApproval: true}}
	for _, tc := range []struct {
		name, opinions string
		rules          *mergewindow.GitHubReadinessRules
		classic        bool
		want           int
		allCurrent     bool
	}{
		{name: "an approval before a merge of main counts where GitHub keeps it", opinions: earlier, rules: kept, want: 1, allCurrent: true},
		{name: "an approval before a merge of main and one at the head count both", opinions: earlier + "," + current, rules: kept, want: 2, allCurrent: true},
		{name: "a dismissed approval does not count", opinions: dismissed, rules: kept},
		{name: "control: an approval at the head counts", opinions: current, rules: kept, want: 1, allCurrent: true},
		{name: "under the last-push rule, an earlier approval does not count", opinions: earlier, rules: lastPush},
		{name: "under the last-push rule, an earlier and a current approval count one", opinions: earlier + "," + current, rules: lastPush, want: 1},
		{name: "under the last-push rule, current and earlier count one", opinions: current + "," + earlier, rules: lastPush, want: 1},
		{name: "under the last-push rule, an approval at the head counts", opinions: current, rules: lastPush, want: 1, allCurrent: true},
		{name: "with the rules unread, an earlier approval does not count", opinions: earlier},
		{name: "with the rules unread, an approval at the head counts", opinions: current, want: 1, allCurrent: true},
		{name: "under classic branch protection, an earlier approval does not count", opinions: earlier, rules: kept, classic: true},
		{name: "under classic branch protection, an approval at the head counts", opinions: current, rules: kept, classic: true, want: 1, allCurrent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var pull windowGitHubPull
			if err := json.Unmarshal([]byte(`{"headRefOid":"h2","latestOpinionatedReviews":{"nodes":[`+tc.opinions+`]}}`), &pull); err != nil {
				t.Fatal(err)
			}
			if got, allCurrent := readinessApprovals(pull, tc.rules, !tc.classic); got != tc.want || allCurrent != tc.allCurrent {
				t.Fatalf("approvals of h2 = %d, all of them counted = %t, want %d and %t", got, allCurrent, tc.want, tc.allCurrent)
			}
		})
	}
}

// A native task's pull request, approved before a merge of main into its branch, stays ready where
// the base's rules do not want an approval after the last push and no classic branch protection
// applies, as GitHub keeps that approval. Under that rule, under classic protection, or where the
// branch read fails, it is not ready.
func TestAnApprovalBeforeAMergeOfMainKeepsANativeTaskReady(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	approval := func(state, commit string) map[string]any {
		return map[string]any{"id": "review-701", "databaseId": 701, "state": state, "submittedAt": "2026-12-30T12:00:00Z",
			"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": commit}}
	}
	for _, row := range []struct {
		name                          string
		review                        map[string]any
		decision                      string
		lastPush, classic, branchGone bool
		want                          string
	}{
		{name: "an approval before a merge of main", review: approval("APPROVED", "approved-7"), decision: "APPROVED", want: "YES"},
		{name: "control: an approval at the head", review: approval("APPROVED", head), decision: "APPROVED", want: "YES"},
		{name: "an approval before a merge of main under the last-push rule", review: approval("APPROVED", "approved-7"), decision: "APPROVED",
			lastPush: true, want: "UNKNOWN"},
		{name: "an approval before a merge of main under classic branch protection", review: approval("APPROVED", "approved-7"), decision: "APPROVED",
			classic: true, want: "UNKNOWN"},
		{name: "an approval before a merge of main where the branch read fails", review: approval("APPROVED", "approved-7"), decision: "APPROVED",
			branchGone: true, want: "UNKNOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := seedTaskReadinessPulls(t, []taskReadinessPushPull{{number: 7, task: "work", digit: "a", baseRef: "main", baseTip: "base"}})
			p := readinessTestPull("MERGEABLE", "base")
			p["headRefOid"], p["reviewDecision"] = head, row.decision
			p["fullDatabaseId"] = testPullRequestID(taskReadinessPushRepo, 7)
			p["repository"] = map[string]any{"fullDatabaseId": testRepositoryID(taskReadinessPushRepo)}
			p["reviewRequests"] = map[string]any{"totalCount": 0}
			p["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}
			p["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{row.review}}
			fake.mu.Lock()
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{map[string]any{"ruleset_id": 71, "type": "pull_request", "parameters": map[string]any{
				"required_approving_review_count": 1, "require_last_push_approval": row.lastPush}}}
			fake.readinessClassic, fake.readinessClassicGone = row.classic, row.branchGone
			fake.mu.Unlock()
			if err := r.sweepGitHubReadiness(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := readTaskReadinessPushPull(t, r, 7).GitHubReadiness; got.State != row.want || got.Head != head {
				t.Fatalf("task readiness %+v, want %s at %s (stored %v)", got, row.want, head, readGitHubReadinessTest(t, r))
			}
		})
	}
}

// A pass asks GitHub whether classic branch protection applies once for each repository and base,
// not once for each pull request: two pull requests approved before a merge of main share one
// branch read, whether it answers or fails.
func TestAPassReadsClassicProtectionOncePerRepositoryAndBase(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("the branch read fails: %t", gone), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			var pulls []map[string]any
			for _, number := range []int{7, 8} {
				head := fmt.Sprintf("head-%d", number)
				p := readinessTestPull("MERGEABLE", "base")
				p["number"], p["headRefOid"], p["headRefName"] = number, head, fmt.Sprintf("branch-%d", number)
				p["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}
				p["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{map[string]any{"id": fmt.Sprintf("review-%d", number),
					"databaseId": number, "state": "APPROVED", "submittedAt": "2026-09-03T12:00:00Z", "author": map[string]any{"login": "alice"},
					"commit": map[string]any{"oid": fmt.Sprintf("approved-%d", number)}}}}
				pulls = append(pulls, p)
			}
			fake.mu.Lock()
			fake.pulls = pulls
			fake.readinessBranchRules = []any{map[string]any{"ruleset_id": 71, "type": "pull_request",
				"parameters": map[string]any{"required_approving_review_count": 1}}}
			fake.readinessClassicGone = gone
			fake.mu.Unlock()
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.classicBranchReads = 0
			fake.mu.Unlock()
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			reads := fake.classicBranchReads
			fake.mu.Unlock()
			if reads != 1 {
				t.Fatalf("the pass read the branch %d times for two pull requests on main, want once", reads)
			}
			got, counted := readGitHubReadinessTest(t, r)["head_approvals"]
			if counted == gone || counted && got != 1.0 {
				t.Fatalf("control: #7's earlier approval counted %v (%t), want it counted only where the branch read answers", got, counted)
			}
		})
	}
}
