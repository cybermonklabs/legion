package delivery

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedDeployProjectOwners(t *testing.T, pool *store.Pool) {
	t.Helper()
	seedDeliveryProject(t, t.Context(), pool)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ELSE', 'Elsewhere', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('ELSE-1', 'ELSE', 1, 'ELSE-1', 'todo', '{"kind":"system","id":"test"}', 'ELSE-1', 'acme/widgets')`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func requireDeployProjectWait(t *testing.T, pool *store.Pool, holder pgx.Tx, pid uint32, answered <-chan error) {
	t.Helper()
	requireIssueWindowWithoutXID(t, pool, holder, pid, answered)
}

func requireDeployProjectEvents(t *testing.T, pool *store.Pool, after int64, deploys ...displaymodel.Deploy) {
	t.Helper()
	var total int
	if err := pool.QueryRow(t.Context(), `select count(*) from events where id > $1`, after).Scan(&total); err != nil || total != 2*len(deploys) {
		t.Fatalf("event increment = %d, %v; want %d", total, err, 2*len(deploys))
	}
	for _, deploy := range deploys {
		payload, err := json.Marshal(deploy)
		if err != nil {
			t.Fatal(err)
		}
		for _, project := range []string{deliveryProject, "ELSE"} {
			var count int
			if err := pool.QueryRow(t.Context(), `select count(*) from events where id > $1 and type = $2
				and project_key = $3 and issue_key is null and artifact_id is null and not notify and payload = $4::jsonb`,
				after, DeployWrittenEventType, project, payload).Scan(&count); err != nil || count != 1 {
				t.Fatalf("deploy %d event on %s = %d, %v; want exactly one matching event", deploy.ID, project, count, err)
			}
		}
	}
}

func TestRecordDeployWaitsForProjectOwnersWithoutXID(t *testing.T) {
	t.Parallel()
	for _, project := range []string{deliveryProject, "ELSE"} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeployProjectOwners(t, pool)
			var after int64
			if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
				t.Fatal(err)
			}
			caller, pid := oneConnectionPool(t, pool)
			broker := events.NewBroker()
			answered := make(chan error, 1)
			var recorded displaymodel.Deploy
			go func() {
				var created bool
				var err error
				recorded, created, err = RecordDeploy(ctx, caller, broker, routeDeploy("renderer", 1))
				if err == nil && !created {
					err = fmt.Errorf("the deploy was not created")
				}
				answered <- err
			}()
			requireDeployProjectWait(t, pool, holder, pid, answered)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "record the deploy after its project owner is released", answered); err != nil {
				t.Fatal(err)
			}
			requireDeployProjectEvents(t, pool, after, recorded)
			if again, created, err := RecordDeploy(ctx, caller, broker, routeDeploy("renderer", 1)); err != nil || created || again.ID != recorded.ID {
				t.Fatalf("repeat = %+v, created=%t, %v", again, created, err)
			}
			requireDeployProjectEvents(t, pool, after, recorded)
		})
	}
}

func TestRecordProductionDeploysWaitsForProjectOwnersWithoutXID(t *testing.T) {
	t.Parallel()
	for _, project := range []string{deliveryProject, "ELSE"} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeployProjectOwners(t, pool)
			base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
			for _, run := range []int64{100, 200} {
				seedDeployRun(t, ctx, pool, run, base, base.Add(time.Duration(run)*time.Minute), DeliveryJobConclusionSuccess)
			}
			var after int64
			if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
				t.Fatal(err)
			}
			caller, pid := oneConnectionPool(t, pool)
			answered := make(chan error, 1)
			go func() {
				count, err := RecordProductionDeploys(withDeliveryID(ctx, "project-owner-window"), caller, events.NewBroker(), settings)
				if err == nil && count != 2 {
					err = fmt.Errorf("recorded %d production deploys, want 2", count)
				}
				answered <- err
			}()
			requireDeployProjectWait(t, pool, holder, pid, answered)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "record production deploys after their project owner is released", answered); err != nil {
				t.Fatal(err)
			}
			var recorded []displaymodel.Deploy
			for _, run := range []int64{100, 200} {
				deploy, err := scanDeploy(pool.QueryRow(ctx, `select `+deployColumns+` from deploys where source = 'delivery_run' and run_id = $1`, run))
				if err != nil || deploy.RunID == nil || *deploy.RunID != run {
					t.Fatalf("run %d deploy = %+v, %v", run, deploy, err)
				}
				recorded = append(recorded, deploy)
			}
			requireDeployProjectEvents(t, pool, after, recorded...)
			if count, err := RecordProductionDeploys(withDeliveryID(ctx, "project-owner-window"), caller, events.NewBroker(), settings); err != nil || count != 0 {
				t.Fatalf("repeat production pass = %d, %v; want 0", count, err)
			}
			requireDeployProjectEvents(t, pool, after, recorded...)
		})
	}
}
