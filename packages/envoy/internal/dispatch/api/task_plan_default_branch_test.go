package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPlanAndTheDefaultBranchOfItsRepositoryAreBothSavedAtOnce(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := newTaskWorkflowRig(t)
	ctx, pool, deps, issue := t.Context(), rig.database.Pool, rig.served.deps, rig.issue.Key
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(issue), repo)
	seedExec(t, rig.database, "record an earlier default branch", `
		update repository_default_branches set default_branch = 'trunk', read_at = now() - interval '1 hour' where repo = $1`, repo)
	merged := time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(ctx, pool, deps.Events, delivery.PullRequestHead{
		Repo: repo, Number: 72, HeadSHA: strings.Repeat("ab", 20), HeadRef: "earlier", BaseRef: "main",
		State: "merged", MergeCommitSHA: originalPullBaseCommit, URL: "https://github.com/acme/widgets/pull/72",
		IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
		EventAt: &merged, CheckedAt: &merged, MergedAt: &merged,
	}); err != nil {
		t.Fatalf("store a pull request of the issue merged outside the default branch of the time: %v", err)
	}
	serveOriginalPull(t, rig, http.StatusOK, repo)

	pause, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = pause.Rollback(context.Background()) })
	if _, err := pause.Exec(ctx, `lock table workflow_nodes in share mode`); err != nil {
		t.Fatalf("pause the plan at the write of its node, once it holds its issue: %v", err)
	}
	plans, branches := make(chan *httptest.ResponseRecorder, 1), make(chan error, 1)
	go func() {
		plans <- rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
		})
	}()
	running := func() {
		select {
		case plan := <-plans:
			t.Fatalf("the plan did not wait: %d %s", plan.Code, plan.Body)
		case err := <-branches:
			t.Fatalf("the default branch did not wait for the plan: %v", err)
		default:
		}
	}
	awaitWaitersBehind(t, pause, 1, "the plan to wait at the write of its node", "the pause", running)
	go func() { branches <- delivery.RecordProjectRepository(ctx, pool, deps.Events, deps.GitHub, repo) }()
	awaitWaitersBehind(t, pause, 2, "the default branch to wait for the plan", "the pause and the plan", running)
	if err := pause.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	wantStatus(t, "save the plan beside its repository's default branch", awaitResponse(t, plans), http.StatusOK)
	if err := testwait.Receive(t, "the write of the default branch", branches); err != nil {
		t.Fatalf("record the default branch beside the plan: %v", err)
	}
	var branch string
	var corrected int
	if err := pool.QueryRow(ctx, `select (select default_branch from repository_default_branches where repo = $1),
		(select count(*) from events where issue_key = $2 and type = $3 and (payload->>'protected')::boolean)`,
		repo, issue, delivery.FinalizedEventType).Scan(&branch, &corrected); err != nil {
		t.Fatal(err)
	}
	if branch != "main" || corrected != 1 {
		t.Fatalf("the default branch is %q and the merge was corrected %d times, want main and once", branch, corrected)
	}
}
