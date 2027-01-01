package delivery

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAChainMadeByHandIsReadUnderItsTrunksRules reads the readiness of a pull request based on the
// head branch of another open pull request, a layer of a chain made by hand that the merge bot
// makes a GitHub stack before it merges it, under the trunk's rules, as a layer of a GitHub stack
// is; a pull request based on any other branch is read under that branch's rules. The trunk is the
// default branch of the repository's row, which the window takes too. GitHub answers a layer's
// review decision under its base branch's rules, which the window never counts, so that decision
// keeps no layer from a full read, and a decision that requires a review or requests changes does
// not complete a layer's read without its trunk's rules; it does for any other pull request.
func TestAChainMadeByHandIsReadUnderItsTrunksRules(t *testing.T) {
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, head := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 1, HeadRef: "lower", HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "open"},
		{Repo: "acme/widgets", Number: 2, HeadRef: "upper", HeadSHA: strings.Repeat("b", 40), BaseRef: "lower", State: "open"},
		{Repo: "acme/widgets", Number: 3, HeadRef: "gone", HeadSHA: strings.Repeat("c", 40), BaseRef: "main", State: "closed"},
	} {
		if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := r.readinessRepo(ctx, repo, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name      string
		pull      windowGitHubPull
		ref       string
		candidate bool
		hand      bool
	}{
		{"on the trunk", windowGitHubPull{Number: 1, State: "OPEN", BaseRef: "main"}, "main", true, false},
		{"on another open pull request's head branch", windowGitHubPull{Number: 2, State: "OPEN", BaseRef: "lower"}, "main", true, true},
		{"on a closed pull request's head branch", windowGitHubPull{Number: 4, State: "OPEN", BaseRef: "gone"}, "gone", false, false},
		{"on a branch no pull request heads", windowGitHubPull{Number: 5, State: "OPEN", BaseRef: "release"}, "release", false, false},
		{"in a GitHub stack", windowGitHubPull{Number: 6, State: "OPEN", BaseRef: "upper", Stack: &windowStack{Number: 9, BaseRef: "main"}}, "main", true, false},
		{"whose stack is not read", windowGitHubPull{Number: 7, State: "OPEN", BaseRef: "lower", StackUnread: true}, "", false, false},
	} {
		for _, decision := range []string{`"APPROVED"`, `null`, `"REVIEW_REQUIRED"`, `"CHANGES_REQUESTED"`} {
			review := windowReviewDecision(json.RawMessage(decision))
			t.Run(row.name+", "+review, func(t *testing.T) {
				row.pull.ReviewDecision, row.pull.Mergeable = json.RawMessage(decision), "MERGEABLE"
				if ref := scope.rulesRef(row.pull); ref != row.ref {
					t.Fatalf("#%d is read under the rules of %q, want %q", row.pull.Number, ref, row.ref)
				}
				judged := review == "APPROVED" || review == "NONE"
				if candidate := scope.candidate(row.pull); candidate != (row.candidate && (judged || row.hand)) {
					t.Fatalf("#%d, read %s, is a candidate for a full read: %t, want %t", row.pull.Number, review, candidate, !candidate)
				}
				if judged {
					return
				}
				facts := &mergewindow.GitHubReadiness{Review: review, Conflict: "MERGEABLE"}
				if covered := scope.covered(row.pull, facts); covered == row.hand {
					t.Fatalf("#%d, read %s with no rules, has its read completed: %t, want %t", row.pull.Number, review, covered, !covered)
				}
			})
		}
	}
}

// TestDeliveryReadsTheRulesOfTheTrunkTheWindowGivesAChainMadeByHand puts delivery's readiness read
// and the window on the same stored facts of a repository's open pull requests. For each pull
// request, delivery reads the rules (rulesRef) of the trunk the window judges it on
// (mergewindow.Trunks of the snapshot delivery gives the window): a chain made by hand to the
// default branch, one above a GitHub stack on another trunk, one that a sibling forks, one beside a
// pull request from a fork on the same branch, which forks nothing, one above a branch a fork or a
// pull request from a repository not read heads too, one above a layer whose stack is not read, and
// one above a closed pull request. A pull request whose own stack was read
// but whose trunk the window does not know, since a layer below it is not read, is judged under the
// rules of its base branch until that layer reads. Each open pull request names the trunk of its
// GitHub stack in stack, "?" where its stack is not read, and the repository of its head branch in
// from, where it was read.
func TestDeliveryReadsTheRulesOfTheTrunkTheWindowGivesAChainMadeByHand(t *testing.T) {
	t.Parallel()
	type open struct {
		n          int
		head, base string
		stack      string
		from       string
		closed     bool
	}
	for _, row := range []struct {
		name string
		prs  []open
		want map[int]string
	}{
		{"a chain to the default branch",
			[]open{{n: 1, head: "l1", base: "main"}, {n: 2, head: "l2", base: "l1"}, {n: 3, head: "l3", base: "l2"}},
			map[int]string{1: "main", 2: "main", 3: "main"}},
		{"above a GitHub stack whose trunk is release",
			[]open{{n: 1, head: "r1", base: "release", stack: "release"}, {n: 2, head: "r2", base: "r1"}},
			map[int]string{1: "release", 2: "release"}},
		{"beside a sibling on the same branch",
			[]open{{n: 1, head: "l1", base: "main"}, {n: 2, head: "l2", base: "l1"}, {n: 3, head: "l3", base: "l1"}},
			map[int]string{1: "main", 2: "l1", 3: "l1"}},
		{"beside a pull request from a fork on the same branch",
			[]open{{n: 1, head: "l1", base: "main"}, {n: 2, head: "l2", base: "l1"}, {n: 3, head: "patch", base: "l1", from: "stranger/widgets"}},
			map[int]string{1: "main", 2: "main", 3: "l1"}},
		{"above a branch a fork heads too",
			[]open{{n: 1, head: "l1", base: "main", from: "acme/widgets"}, {n: 2, head: "l1", base: "release", from: "stranger/widgets"}, {n: 3, head: "l2", base: "l1"}},
			map[int]string{1: "main", 2: "release", 3: "main"}},
		{"above a branch a pull request from a repository not read heads too",
			[]open{{n: 1, head: "l1", base: "release"}, {n: 2, head: "l1", base: "main"}, {n: 3, head: "l2", base: "l1"}},
			map[int]string{1: "release", 2: "main", 3: "l1"}},
		{"above a layer whose stack is not read",
			[]open{{n: 1, head: "l1", base: "main"}, {n: 2, head: "l2", base: "l1", stack: "?"}, {n: 3, head: "l3", base: "l2"}},
			map[int]string{1: "main", 2: "", 3: "l2"}},
		{"above a closed pull request",
			[]open{{n: 1, head: "l1", base: "main", closed: true}, {n: 2, head: "l2", base: "l1"}},
			map[int]string{2: "l1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _ := newReadinessTestReconcile(t)
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ('acme/widgets', 'main', 'base', '{}', now())
				on conflict (repo) do update set default_branch = excluded.default_branch`); err != nil {
				t.Fatal(err)
			}
			pulls := map[int]windowGitHubPull{}
			for _, p := range row.prs {
				sha, state := fmt.Sprintf("head-%d", p.n), "open"
				if p.closed {
					state = "closed"
				}
				if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: p.n, HeadSHA: sha, HeadRef: p.head, BaseRef: p.base, State: state}); err != nil {
					t.Fatalf("seed #%d: %v", p.n, err)
				}
				if p.closed {
					continue
				}
				payload := map[string]any{"kind": "pr", "action": "opened", "number": fmt.Sprint(p.n),
					"head_sha": sha, "head_ref": p.head, "base_ref": p.base, "draft": "false", "stack_read": "true"}
				if p.from != "" {
					payload["head_repo"] = p.from
				}
				pull := windowGitHubPull{Number: p.n, State: "OPEN", BaseRef: p.base}
				switch p.stack {
				case "":
				case "?":
					pull.StackUnread = true
				default:
					payload["stack_number"], payload["stack_base_ref"] = "9", p.stack
					pull.Stack = &windowStack{Number: 9, BaseRef: p.stack}
				}
				recordWindowPayload(t, ctx, r.pool, payload)
				if pull.StackUnread {
					if _, err := r.pool.Exec(ctx, `
						update pull_request_window_facts set unread = array_append(unread, $1) where repo = 'acme/widgets' and number = $2`,
						mergewindow.UnreadStack, p.n); err != nil {
						t.Fatal(err)
					}
				}
				pulls[p.n] = pull
			}
			s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
			if err != nil {
				t.Fatal(err)
			}
			trunks := mergewindow.Trunks(s)
			scope, err := r.readinessRepo(ctx, repo, "main", nil)
			if err != nil {
				t.Fatal(err)
			}
			for n, want := range row.want {
				got := scope.rulesRef(pulls[n])
				if got != want {
					t.Errorf("delivery reads #%d under the rules of %q, want %q", n, got, want)
				}
				window := ""
				if trunk, ok := trunks[n]; !ok {
					t.Errorf("UNKNOWN: the window's snapshot holds no #%d", n)
				} else if !pulls[n].StackUnread {
					window = trunk.Branch
					if !trunk.Known {
						window = pulls[n].BaseRef
					}
				}
				if got != window {
					t.Errorf("delivery reads #%d under the rules of %q, but the window judges it on the trunk %q", n, got, window)
				}
			}
		})
	}
}

func seedHandLayer(t *testing.T, r *WindowReconcile, o *mergewindow.GitHubReadiness) {
	t.Helper()
	ctx := t.Context()
	for _, head := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 1, HeadRef: "l1", HeadSHA: "head-1", BaseRef: "main", State: "open"},
		{Repo: "acme/widgets", Number: 2, HeadRef: "l2", HeadSHA: "head-2", BaseRef: "l1", State: "open"},
	} {
		if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, stack_head, stack_base, github_readiness)
		values ('acme/widgets', 2, 'head-2', 'head-2', 'l1', $1)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, stack_head = excluded.stack_head,
			stack_base = excluded.stack_base, stack_number = null, stack_base_ref = null, github_readiness = excluded.github_readiness`, o); err != nil {
		t.Fatal(err)
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	scope, err := r.readinessRepo(ctx, repo, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ref := scope.rulesRef(windowGitHubPull{Number: 2, State: "OPEN", BaseRef: "l1"}); ref != o.Rules.Ref {
		t.Fatalf("UNKNOWN: delivery reads #2 under the rules of %q, not %q, so the facts are not the ones it stores", ref, o.Rules.Ref)
	}
}

// TestAStatusOfACheckTheTrunksRulesRequireMakesAHandLayersReadDue delivers a status on the head of
// a layer of a chain made by hand, whose facts hold the rules of its chain's trunk that delivery
// reads for it. A status of a check those rules require makes the layer's read due at once; a status
// of a check they do not require leaves its facts as they are.
func TestAStatusOfACheckTheTrunksRulesRequireMakesAHandLayersReadDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		context string
		due     bool
	}{{"extra", true}, {"other", false}} {
		t.Run(row.context, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _ := newReadinessTestReconcile(t)
			seedWindowRepository(t, ctx, r.pool)
			seedHandLayer(t, r, &mergewindow.GitHubReadiness{Head: "head-2", BaseRef: "l1", Base: "head-1", Review: "APPROVED", Conflict: "MERGEABLE",
				Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"ci-ok", "extra"}, Checks: mergewindow.BranchRules{Read: true}},
				HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: "head-2", Contexts: []mergewindow.GitHubCheckEvidence{
					{Name: "ci-ok", State: "COMPLETED", Conclusion: "SUCCESS"}}}})
			tx, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			status := &windowReadinessStatus{SHA: "head-2", Context: row.context, State: "pending"}
			if err := invalidateWindowReadiness(ctx, tx, windowSource{repo: "acme/widgets", readinessStatus: status}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var due, checks bool
			if err := r.pool.QueryRow(ctx, `
				select github_readiness_invalidated_at is not null,
					coalesce(jsonb_typeof(github_readiness->'head_checks'), 'null') <> 'null'
				from pull_request_window_facts where repo = 'acme/widgets' and number = 2`).Scan(&due, &checks); err != nil {
				t.Fatal(err)
			}
			if due != row.due || checks == row.due {
				t.Fatalf("a status of %s on #2 left its read due %t with its head checks kept %t; want due %t", row.context, due, checks, row.due)
			}
		})
	}
}

// TestATaskOwnedLayerOfAChainMadeByHandIsReadUnderItsTrunksRules reads the workflow of the task
// that owns #2, a layer of a chain made by hand, fully read under the rules of its chain's trunk,
// main, which delivery reads for it, with the GitHub identities of the pull request on its head row
// and on its facts. GitHub answers #2's review decision under its base branch's rules, so that
// decision never counts: where main's rules require an approval, the task does not read #2 ready
// until it is a layer of a GitHub stack, whose decision GitHub gives under main's rules; where main's
// rules require no review, it reads #2 ready whatever its base branch's decision.
func TestATaskOwnedLayerOfAChainMadeByHandIsReadUnderItsTrunksRules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		review    string
		approvals int
		reviews   mergewindow.ReviewRules
		stack     bool
		want      string
	}{
		{"approved under its base branch's rules, where main's rules require an approval", "APPROVED", 1, mergewindow.ReviewRules{Approvals: 1}, false, "UNKNOWN"},
		{"with a review required under its base branch's rules, where main's rules require none", "REVIEW_REQUIRED", 0, mergewindow.ReviewRules{}, false, "YES"},
		{"approved in a GitHub stack on main, whose rules require an approval", "APPROVED", 1, mergewindow.ReviewRules{Approvals: 1}, true, "YES"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _ := newReadinessTestReconcile(t)
			seedWindowRepository(t, ctx, r.pool)
			if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{"acme/widgets"}); err != nil {
				t.Fatal(err)
			}
			seedLinkIssues(t, ctx, r.pool, 1)
			const issue = "LINK-1"
			repositoryID, pullID := testRepositoryID("acme/widgets"), testPullRequestID("acme/widgets", 2)
			seedHandLayer(t, r, &mergewindow.GitHubReadiness{Head: "head-2", BaseRef: "l1", Base: "head-1", Review: row.review, Conflict: "MERGEABLE",
				RepositoryID: repositoryID, PullID: pullID, ReadAt: windowTestStart, HeadApprovals: row.approvals, OpenReviewRequests: new(0),
				Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}, Reviews: row.reviews}})
			if row.stack {
				if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set stack_number = 9, stack_base_ref = 'main'
					where repo = 'acme/widgets' and number = 2`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.pool.Exec(ctx, `update pull_request_heads
				set issue_key = $1, attribution_complete = true, event_at = now(), verified_repository_head_sha = head_sha,
					verified_head_repository = repo, verified_repository_event_at = now(),
					pull_repository_id = $2, pull_request_id = $3,
					verified_repository_pull_repository_id = $2, verified_repository_pull_request_id = $3
				where repo = 'acme/widgets' and number = 2`, issue, repositoryID, pullID); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
				values ('acme/widgets', 'l1', 'head-1', now())
				on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`); err != nil {
				t.Fatal(err)
			}
			tx, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			generation, source := int64(1), workflowstore.PlanSourceDefault
			plan, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
				ID: "5b0c4a8e-2f7d-4c1e-9a36-8d2e7f1b4c05", Issue: issue, Generation: &generation, Source: &source,
				Tasks: []workflowstore.PlanTask{
					{ID: "work", Role: "implementer"},
					{ID: "review", Role: "reviewer", Needs: &[]string{"work"}},
				},
			}, model.Actor{Kind: "system", ID: "test"}, windowTestStart)
			if err != nil {
				t.Fatal(err)
			}
			if err := workflowstore.SyncTaskPlan(ctx, tx, issue, nil, &plan, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests
				(repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
				values ('acme/widgets', 2, $1, 'default/work', $2, $3)`, issue, repositoryID, pullID); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			workflow, err := workflowstore.ReadTaskWorkflow(ctx, r.pool, issue)
			if err != nil {
				t.Fatal(err)
			}
			pull := workflow.Pull("acme/widgets", 2)
			if pull == nil || pull.Head != "head-2" || pull.Base != "l1" || pull.RepositoryID != repositoryID || pull.PullID != pullID {
				t.Fatalf("UNKNOWN: the task reads #2 as %+v, want it at head-2 on l1 with its GitHub identities", pull)
			}
			if got := pull.GitHubReadiness; got == nil || got.State != row.want || got.Head != "head-2" {
				t.Fatalf("the task reads #2's GitHub readiness %+v, want %s at head-2", got, row.want)
			}
		})
	}
}
