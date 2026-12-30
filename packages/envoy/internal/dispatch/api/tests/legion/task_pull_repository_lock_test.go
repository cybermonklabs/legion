//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type branchPlanGate struct{ *storetest.StatementGate }

func (g branchPlanGate) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		g.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
	}
	return ctx
}

func (branchPlanGate) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (branchPlanGate) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestATaskPlanAndADefaultBranchCorrectionKeepTheirLockOrder(t *testing.T) {
	t.Parallel()
	gate := branchPlanGate{storetest.NewStatementGate()}
	tour := testserver.NewRouteTourTracing(t, gate)
	issue := tour.Issue(t)
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue,
		Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	const repo = "acme/widgets"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue.Key), repo)
	rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	at := time.Now().UTC().Add(-time.Minute)
	merged := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: repo, Number: 72, HeadSHA: strings.Repeat("d", 40), HeadRef: "work", BaseRef: "main",
		State: "merged", MergeCommitSHA: strings.Repeat("e", 40), IssueKey: &issue.Key,
		AttributionSource: "branch", AttributionComplete: true, EventAt: &at, CheckedAt: &at,
	})
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(tour.Served).Events, merged); err != nil {
		t.Fatal(err)
	}
	var prior int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key=$1
		and type='pull_request.finalized' and payload @> '{"repository":"acme/widgets","number":72,"protected":true}'`, issue.Key).Scan(&prior); err != nil || prior != 1 {
		t.Fatalf("the correction has %d protected finalized events of %s#72 on issue %s, error %v, want one", prior, repo, issue.Key, err)
	}
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	paused, release := make(chan uint32, 1), make(chan struct{})
	closeRelease := sync.OnceFunc(func() { close(release) })
	defer closeRelease()
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "dispatch.repository-default-branch:") &&
			strings.Contains(data.SQL, "pull-request-link-read:") && strings.Contains(data.SQL, "pg_advisory_xact_lock_shared")
	}, func(_ context.Context, conn *pgx.Conn) {
		paused <- conn.PgConn().PID()
		<-release
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 2,
			"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": 73}},
		})
	}()
	writerPID := testwait.UntilBeforeAnswer(t, "the plan's shared repository acquisition", "the plan save", answered, func() (uint32, bool) {
		select {
		case pid := <-paused:
			return pid, true
		default:
			return 0, false
		}
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"id": apitest.TestRepositoryIDOf(repo), "full_name": repo, "default_branch": "other"})
	})
	apitest.SeedExec(t, rig.Database, "make the same repository's default branch due", `update repository_default_branches
		set read_at = now() - interval '2 hours' where repo=$1`, repo)
	corrector := storetest.Reopened(t, rig.Database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["deadlock_timeout"] = "1h"
	})
	var correctorPID uint32
	if err := corrector.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&correctorPID); err != nil {
		t.Fatal(err)
	}
	corrected := make(chan error, 1)
	go func() {
		corrected <- delivery.RefreshRepositoryBranches(t.Context(), corrector.Pool, api.ServerDepsForTest(tour.Served).Events, api.ServerDepsForTest(tour.Served).GitHub)
	}()
	correctionErr, ended := storetest.WaitForQueuedBehindBackend(t, rig.Database, writerPID, correctorPID, corrected)
	closeRelease()
	if ended {
		t.Errorf("the default-branch correction answered before the plan released its held statement: %v", correctionErr)
	}
	response := testwait.Receive(t, "the plan binding the observed pull", answered)
	if !ended {
		correctionErr = testwait.Receive(t, "the default branch correction", corrected)
	}
	if correctionErr != nil {
		t.Errorf("the correction: %v", correctionErr)
	}
	apitest.WantStatus(t, "bind the observed pull beside the same issue's default branch correction", response, http.StatusOK)
	var corrections int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key=$1
		and type='pull_request.finalized' and payload @> '{"repository":"acme/widgets","number":72,"protected":false}'`, issue.Key).Scan(&corrections); err != nil || corrections != 1 {
		t.Errorf("same-repository correction events for %s: %d, error %v, want one", issue.Key, corrections, err)
	}
	var bound string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select issue_key from workflow_task_pull_requests where repo=$1 and number=73`, repo).Scan(&bound); err != nil || bound != issue.Key {
		t.Errorf("the observed pull bound to %q, error %v, want %s", bound, err, issue.Key)
	}
}
