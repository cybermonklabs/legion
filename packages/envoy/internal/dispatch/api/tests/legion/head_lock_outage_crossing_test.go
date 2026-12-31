//go:build testhooks

package legion_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func outageCrossingStore(t *testing.T, database *store.Store, deadlockTimeout string) (*store.Store, uint32) {
	t.Helper()
	one := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["deadlock_timeout"] = deadlockTimeout
	})
	var pid uint32
	if err := one.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of a crossing's connection: %v", err)
	}
	return one, pid
}

func outageRunCommit(id int64) string { return fmt.Sprintf("%040x", id) }

func seedOutageDeployRun(t *testing.T, pool *store.Pool, repo string, id int64, pullRequest *int, done time.Time) {
	t.Helper()
	created, success := done.Add(-time.Hour), delivery.DeliveryJobConclusionSuccess
	if err := delivery.UpsertRun(t.Context(), pool, delivery.DeliveryRun{
		Repo: repo, RunID: id, Kind: delivery.DeliveryRunKindDeploy, PRNumber: pullRequest, HeadSHA: outageRunCommit(id),
		HeadCommitAt: created, CreatedAt: &created, StartedAt: created, CompletedAt: &done,
		URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id), HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("seed deploy run %d: %v", id, err)
	}
	if err := delivery.UpsertRunJobs(t.Context(), pool, repo, id, nil, []delivery.DeliveryRunJob{{
		Repo: repo, RunID: id, Name: "release / release", StartedAt: &created, CompletedAt: &done, Conclusion: &success,
	}}, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("seed the jobs of deploy run %d: %v", id, err)
	}
}

// TestADeployRecorderAnOutageJoinAndAHeadsIssueMoveDoNotDeadlock stops the recorder between its two deploys, behind an
// uncommitted deploy of the later run.
func TestADeployRecorderAnOutageJoinAndAHeadsIssueMoveDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		repo         = "acme/widgets"
		number       = 501
		named, later = int64(100), int64(200)
	)
	r := testserver.NewOutageRig(t)
	ctx, pool := testwait.Context(t), r.Database.Pool
	outage := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the join that opens the outage",
		r.Send(t, "crossing-open", apitest.OutageJoin(1, 11, "A/x", "launch refused")), http.StatusOK)).Issue
	other := testserver.SeedProject(t, r.BrokerTokenRig, "MOVE", "Other").Issue
	if _, err := pool.Exec(ctx, `update projects set default_repo = $1 where key = $2`, repo, apitest.BrokerTestProject); err != nil {
		t.Fatalf("give the outage's project the deployed repository: %v", err)
	}
	settings, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: repo, DeployWorkflowPath: ".github/workflows/deploy.yml", ProductionJobNames: []string{"release / release"},
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml", PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"})
	if err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: outageRunCommit(named), HeadRef: "work", BaseRef: "main", State: "open",
		IssueKey: &outage, AttributionComplete: true, AttributionReason: "the head branch work",
	}
	if err := delivery.UpsertPullRequestHead(ctx, pool, events.NewBroker(), head); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	done := time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC)
	seedOutageDeployRun(t, pool, repo, named, new(number), done)
	seedOutageDeployRun(t, pool, repo, later, nil, done.Add(time.Hour))

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the later run's deploy: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if tag, err := holder.Exec(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, recorded_by)
		select repo, 'delivery', head_sha, completed_at, 'delivery_run', run_id, '{"kind":"system","id":"holder"}'
		from delivery_runs where repo = $1 and run_id = $2`, repo, later); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the deploy of run %d: %d rows, %v", later, tag.RowsAffected(), err)
	}

	recorder, recorderPID := outageCrossingStore(t, r.Database, "100ms")
	recorded := make(chan error, 1)
	go func() {
		n, err := delivery.RecordProductionDeploys(ctx, recorder.Pool, events.NewBroker(), settings)
		if err == nil && n != 2 {
			err = fmt.Errorf("recorded %d deploys, want 2", n)
		}
		recorded <- err
	}()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, recorderPID, recorded); ended {
		t.Fatalf("the deploys were recorded (%v) while the deploy of run %d was held", err, later)
	}

	mover, moverPID := outageCrossingStore(t, r.Database, "1h")
	moved := make(chan error, 1)
	head.IssueKey = &other
	go func() { moved <- delivery.UpsertPullRequestHead(ctx, mover.Pool, events.NewBroker(), head) }()
	moveErr, moveEnded := storetest.WaitForQueuedBehindBackend(t, r.Database, recorderPID, moverPID, moved)

	joined := make(chan *httptest.ResponseRecorder, 1)
	go func() { joined <- r.Send(t, "crossing-join", apitest.OutageJoin(1, 12, "B/y", "no pod")) }()
	join, joinEnded, _ := storetest.AwaitOwnerLockWaiter(t, r.Database, "the outage join", joined)
	t.Logf("behind the recorder: the head's issue move waits %t, the outage join waits %t", !moveEnded, !joinEnded)

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release run %d: %v", later, err)
	}
	if err := testwait.Receive(t, "the deploy recorder to end", recorded); err != nil {
		t.Errorf("record the production deploys: %v", err)
	}
	if !moveEnded {
		moveErr = testwait.Receive(t, "the head's issue move to end", moved)
	}
	if moveErr != nil {
		t.Errorf("move the head's issue: %v", moveErr)
	}
	if !joinEnded {
		join = testwait.Receive(t, "the outage join to end", joined)
	}
	apitest.WantStatus(t, "the outage join", join, http.StatusOK)
	if t.Failed() {
		t.FailNow()
	}

	var credited string
	var deploys, written, comments, moves int
	var runReached, deployReached bool
	if err := pool.QueryRow(ctx, `select
			(select issue_key from pull_request_heads where repo = $1 and number = $2),
			(select count(*) from deploys where source = 'delivery_run' and run_id in ($3, $4)),
			(select count(*) from events where project_key = $5 and type = $6),
			(select count(*) from comments where issue_key = $7),
			(select count(*) from events where type = $8 and issue_key in ($7, $9)),
			(select coalesce('MOVE' = any(target_project_keys), false) from delivery_runs where repo = $1 and run_id = $3),
			(select coalesce('MOVE' = any(target_project_keys), false) from deploys where source = 'delivery_run' and run_id = $3)`,
		repo, number, named, later, apitest.BrokerTestProject, model.DeployWritten.Type(), outage, model.IssuePullRequestAttributionChanged.Type(), other).
		Scan(&credited, &deploys, &written, &comments, &moves, &runReached, &deployReached); err != nil {
		t.Fatalf("read what the crossing committed: %v", err)
	}
	if credited != other || moves != 3 {
		t.Errorf("the head is credited to %q after %d attribution events, want %s after the first credit's one and the move's two", credited, moves, other)
	}
	if deploys != 2 || written != 2 {
		t.Errorf("the recorder left %d deploys and %d %s events, want 2 of each", deploys, written, model.DeployWritten.Type())
	}
	if comments != 2 {
		t.Errorf("the outage holds %d comments, want one for each join", comments)
	}
	if !runReached || !deployReached {
		t.Errorf("the move reached run %d %t and its deploy %t, want both to carry the new issue's project", named, runReached, deployReached)
	}
}
