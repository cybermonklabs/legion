package delivery

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeployIsRecordedOnceForEachProductionRunAndMovedByItsReRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 880)
	var artifact string
	if err := pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, 'deploy-check', 'deploy.md', 'doc', '{"kind":"system","id":"test"}') returning id`, issue, deliveryProject).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		values ($1, $1, $2, 'live', 1, 'digest', 'tester', $3, 'pass', '{"kind":"system","id":"test"}', 'production', 'delivery')`, issue, artifact, fmt.Sprintf("%040d", 100)); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for _, id := range []int64{100, 200} {
		seedDeployRun(t, ctx, pool, id, base, base.Add(time.Duration(id/100)*time.Hour), DeliveryJobConclusionSuccess)
	}
	broker := events.NewBroker()
	pass := func(want int) {
		t.Helper()
		got, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
		if err != nil || got != want {
			t.Fatalf("record production deploys = %d, %v, want %d", got, err, want)
		}
		if _, err := FanOutDeploys(ctx, pool, broker); err != nil {
			t.Fatalf("fan the deploys out: %v", err)
		}
	}
	current := func(commit string, at time.Time) {
		t.Helper()
		deploys, err := CurrentDeploys(ctx, pool, "acme/widgets")
		if err != nil || len(deploys) != 1 {
			t.Fatalf("current deploys = %+v, %v", deploys, err)
		}
		got := deploys[0]
		if got.Program != "delivery" || got.Commit != commit || !got.DeployedAt.Equal(at) || got.Source != "delivery_run" || got.RecordedBy != DeployedEventActor {
			t.Fatalf("current deploy = %+v, want %s since %s and the delivery writer", got, commit, at)
		}
	}
	countEvents := func(want int) {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from events where type = 'deploy.recorded' and issue_key = $1`, issue).Scan(&count); err != nil || count != want {
			t.Fatalf("deploy events = %d, %v, want %d", count, err, want)
		}
	}
	pass(2)
	current(fmt.Sprintf("%040d", 200), base.Add(2*time.Hour))
	countEvents(0)
	pass(0)
	seedDeployRun(t, ctx, pool, 300, base, base.Add(3*time.Hour), DeliveryJobConclusionSuccess)
	pass(1)
	current(fmt.Sprintf("%040d", 300), base.Add(3*time.Hour))
	countEvents(1)
	seedDeployRun(t, ctx, pool, 100, base, base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := pool.Exec(ctx, `update delivery_runs set run_attempt = 2 where repo = 'acme/widgets' and run_id = 100`); err != nil {
		t.Fatal(err)
	}
	pass(1)
	current(fmt.Sprintf("%040d", 100), base.Add(4*time.Hour))
	countEvents(2)
	var attempt *int
	if err := pool.QueryRow(ctx, `select run_attempt from deploys where source = 'delivery_run' and run_id = 100`).Scan(&attempt); err != nil || attempt == nil || *attempt != 2 {
		t.Fatalf("rerun attempt = %v, %v, want 2", attempt, err)
	}
	seedDeployRun(t, ctx, pool, 100, base, base.Add(5*time.Hour), DeliveryJobConclusionSuccess)
	pass(1)
	current(fmt.Sprintf("%040d", 100), base.Add(4*time.Hour))
	countEvents(2)
	seedDeployRun(t, ctx, pool, 400, base, base.Add(6*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := pool.Exec(ctx, `update delivery_runs set head_sha = $1 where repo = 'acme/widgets' and run_id = 400`, fmt.Sprintf("%040d", 100)); err != nil {
		t.Fatal(err)
	}
	pass(1)
	current(fmt.Sprintf("%040d", 100), base.Add(4*time.Hour))
	countEvents(2)
	pass(0)
	seedDeployRun(t, ctx, pool, 500, base, base.Add(7*time.Hour), DeliveryJobConclusionSuccess)
	pass(1)
	current(fmt.Sprintf("%040d", 500), base.Add(7*time.Hour))
	countEvents(3)
	pass(0)
	countEvents(3)
}

func TestAWorkflowRunKeepsItsKnownOrUnknownAttempt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, attempt string
		want          *int
	}{
		{"absent", "", nil}, {"second attempt", `,"run_attempt":2`, new(2)},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			var item workflowRunItem
			body := fmt.Sprintf(`{"id":700,"head_sha":%q,"head_branch":"main","created_at":"2026-11-20T00:00:00Z"%s}`, fmt.Sprintf("%040d", 700), test.attempt)
			if err := json.Unmarshal([]byte(body), &item); err != nil {
				t.Fatal(err)
			}
			run := StoredRun("acme/widgets", DeliveryRunKindDeploy, fetchedRunFromItem(item))
			if err := UpsertRun(ctx, pool, run); err != nil {
				t.Fatal(err)
			}
			stored, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = 'acme/widgets' and run_id = 700`))
			if err != nil {
				t.Fatal(err)
			}
			if (stored.RunAttempt == nil) != (test.want == nil) || test.want != nil && *stored.RunAttempt != *test.want {
				t.Fatalf("stored attempt = %v, want %v", stored.RunAttempt, test.want)
			}
			completed := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
			if err := UpsertRunJobs(ctx, pool, "acme/widgets", 700, test.want, []DeliveryRunJob{{
				Repo: "acme/widgets", RunID: 700, Name: settings.Production().JobNames[0], CompletedAt: &completed, Conclusion: new(DeliveryJobConclusionSuccess),
			}}, ListedAfterEnd(run.RunAttempt)); err != nil {
				t.Fatal(err)
			}
			if _, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil {
				t.Fatal(err)
			}
			deploys, err := CurrentDeploys(ctx, pool, "acme/widgets")
			if err != nil || len(deploys) != 1 {
				t.Fatalf("deploy record = %+v, %v", deploys, err)
			}
			got := deploys[0].RunAttempt
			if (got == nil) != (test.want == nil) || test.want != nil && *got != *test.want {
				t.Fatalf("deploy attempt = %v, want %v", got, test.want)
			}
			wire, err := json.Marshal(deploys[0])
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			value, present := decoded["run_attempt"]
			if !present || test.want == nil && value != nil || test.want != nil && value != float64(*test.want) {
				t.Fatalf("daemon's run_attempt field = %s, want explicit null or attempt 2", wire)
			}
		})
	}
}

func TestRecordDeployAnswersARepeatWithTheStoredRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first, created, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
	if err != nil || !created {
		t.Fatalf("record the first deploy = created %v, %v; want a new row", created, err)
	}
	again := routeDeploy("renderer", 1)
	again.DeployedAt = again.DeployedAt.Add(time.Hour)
	if repeat, created, err := RecordDeploy(ctx, pool, events.NewBroker(), again); err != nil || created || repeat.ID != first.ID {
		t.Fatalf("record the current commit again = row %d, created %v, %v; want row %d, not created", repeat.ID, created, err, first.ID)
	}
	generation := int64(3)
	generated := routeDeploy("renderer", 2)
	generated.Generation = &generation
	second, created, err := RecordDeploy(ctx, pool, events.NewBroker(), generated)
	if err != nil || !created {
		t.Fatalf("record generation 3 = created %v, %v; want a new row", created, err)
	}
	elsewhere := routeDeploy("renderer", 3)
	elsewhere.Generation = &generation
	for name, deploy := range map[string]displaymodel.Deploy{"at its own commit": generated, "at another commit": elsewhere} {
		if repeat, created, err := RecordDeploy(ctx, pool, events.NewBroker(), deploy); err != nil || created || repeat.ID != second.ID {
			t.Fatalf("record generation 3 again %s = row %d, created %v, %v; want row %d, not created", name, repeat.ID, created, err, second.ID)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where program = 'renderer'`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("the renderer's deploys = %d, %v; want 2", rows, err)
	}
}

func TestEveryDeployWriteAppendsDeployWrittenOnTheProjectsOfItsRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	seedGadgetsIssue(t, ctx, pool, 1)
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ELSE', 'Elsewhere', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ('ELSE-1', 'ELSE', 1, 'ELSE-1', 'todo', '{"kind":"system","id":"test"}'::jsonb, 'ELSE-1', $1)`, deliveryRepo); err != nil {
		t.Fatal(err)
	}
	type written struct {
		project string
		deploy  displaymodel.Deploy
		notify  bool
	}
	read := func() []written {
		t.Helper()
		rows, err := pool.Query(ctx, `select project_key, payload, notify from events where type = $1 order by id`, DeployWrittenEventType)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []written
		for rows.Next() {
			var one written
			var payload []byte
			if err := rows.Scan(&one.project, &payload, &one.notify); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(payload, &one.deploy); err != nil {
				t.Fatal(err)
			}
			got = append(got, one)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	attempt := func(value *int) string {
		if value == nil {
			return "unknown"
		}
		return fmt.Sprint(*value)
	}
	appended := func(from int, deploy displaymodel.Deploy) {
		t.Helper()
		got := read()
		if len(got) != from+2 {
			t.Fatalf("%d deploy.written events, want %d: %d before and one on each of DLVY and ELSE", len(got), from+2, from)
		}
		for index, project := range []string{deliveryProject, "ELSE"} {
			one := got[from+index]
			if one.project != project || one.notify || one.deploy.ID != deploy.ID || one.deploy.Repo != deploy.Repo ||
				one.deploy.Program != deploy.Program || one.deploy.Commit != deploy.Commit || !one.deploy.DeployedAt.Equal(deploy.DeployedAt) ||
				one.deploy.Source != deploy.Source || one.deploy.URL != deploy.URL || attempt(one.deploy.RunAttempt) != attempt(deploy.RunAttempt) ||
				one.deploy.RecordedBy.Kind != deploy.RecordedBy.Kind || one.deploy.RecordedBy.ID != deploy.RecordedBy.ID {
				t.Fatalf("event %d is %+v on %s, notify %t; want deploy %+v on %s, quiet", from+index, one.deploy, one.project, one.notify, deploy, project)
			}
		}
	}
	stored := func(runID int64) displaymodel.Deploy {
		t.Helper()
		deploy, err := scanDeploy(pool.QueryRow(ctx, `select `+deployColumns+` from deploys where source = 'delivery_run' and run_id = $1`, runID))
		if err != nil {
			t.Fatalf("read the deploy of run %d: %v", runID, err)
		}
		return deploy
	}

	route := routeDeploy("renderer", 1)
	route.RecordedBy = model.Actor{Kind: "user", ID: "alice"}
	first, created, err := RecordDeploy(ctx, pool, events.NewBroker(), route)
	if err != nil || !created {
		t.Fatalf("record the route's deploy = created %v, %v; want a new row", created, err)
	}
	appended(0, first)
	if _, created, err := RecordDeploy(ctx, pool, events.NewBroker(), route); err != nil || created {
		t.Fatalf("record the route's deploy again = created %v, %v; want the stored row", created, err)
	}
	if got := read(); len(got) != 2 {
		t.Fatalf("a repeat appended deploy.written: %d events, want 2", len(got))
	}

	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 300, base, base.Add(3*time.Hour), DeliveryJobConclusionSuccess)
	if recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || recorded != 1 {
		t.Fatalf("record production deploys = %d, %v, want 1", recorded, err)
	}
	run := stored(300)
	appended(2, run)
	seedDeployRun(t, ctx, pool, 300, base, base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := pool.Exec(ctx, `update delivery_runs set run_attempt = 2 where repo = $1 and run_id = 300`, deliveryRepo); err != nil {
		t.Fatal(err)
	}
	if recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || recorded != 1 {
		t.Fatalf("record the rerun = %d, %v, want 1", recorded, err)
	}
	rerun := stored(300)
	if rerun.ID != run.ID || !rerun.DeployedAt.Equal(run.DeployedAt) || !rerun.DeployedAt.Equal(base.Add(3*time.Hour)) || attempt(rerun.RunAttempt) != "2" {
		t.Fatalf("the rerun's row is %+v, want row %d moved to attempt 2 with its deploy time %s kept", rerun, run.ID, base.Add(3*time.Hour))
	}
	appended(4, rerun)
	if recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || recorded != 0 {
		t.Fatalf("a pass with nothing new = %d, %v, want 0", recorded, err)
	}
	if got := read(); len(got) != 6 {
		t.Fatalf("a pass with nothing new appended deploy.written: %d events, want 6", len(got))
	}

	if announced := deployEventsOf(t, ctx, pool); len(announced) != 0 {
		t.Fatalf("control: deploy.recorded announced %v, want none, since no issue checks these programs live", announced)
	}
}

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
	if early, returned := storetest.WaitForQueuedBehind(t, holder, pid, answered); returned {
		t.Fatalf("deploy operation returned before waiting for its project owner: %v", early)
	}
	if held, err := storetest.HoldsTransactionID(t.Context(), &store.Store{Pool: pool}, pid); err != nil || held {
		t.Fatalf("deploy backend %d holds a permanent transaction-id lock while waiting: %t, %v", pid, held, err)
	}
	if _, err := holder.Exec(t.Context(), `select pg_stat_clear_snapshot()`); err != nil {
		t.Fatal(err)
	}
	var xid *string
	var ownDatabase bool
	if err := holder.QueryRow(t.Context(), `select backend_xid::text, datname = current_database()
		from pg_stat_activity where pid = $1`, pid).Scan(&xid, &ownDatabase); err != nil || xid != nil || !ownDatabase {
		t.Fatalf("deploy backend %d: backend_xid=%v, current database=%t, error=%v", pid, xid, ownDatabase, err)
	}
	var advisory int
	if err := holder.QueryRow(t.Context(), `select count(*) from pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and granted`+advisorystore.WithoutRequestKeyHolder).Scan(&advisory); err != nil || advisory != 1 {
		t.Fatalf("project holder has %d advisory locks, %v; want only its project owner", advisory, err)
	}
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
			published, unsubscribe := broker.Subscribe()
			defer unsubscribe()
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
			select {
			case event := <-published:
				t.Fatalf("published before commit: %+v", event)
			default:
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "record the deploy after its project owner is released", answered); err != nil {
				t.Fatal(err)
			}
			requireDeployProjectEvents(t, pool, after, recorded)
			for range 2 {
				event := testwait.Receive(t, "publish the committed deploy event", published)
				if event.Type != DeployWrittenEventType {
					t.Fatalf("published event = %+v", event)
				}
			}
			current, err := currentDeploy(ctx, pool, recorded.Repo, recorded.Program)
			if err != nil || current.ID != recorded.ID {
				t.Fatalf("current deploy = %+v, %v; want %+v", current, err, recorded)
			}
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
			broker := events.NewBroker()
			published, unsubscribe := broker.Subscribe()
			defer unsubscribe()
			answered := make(chan error, 1)
			go func() {
				count, err := RecordProductionDeploys(withDeliveryID(ctx, "project-owner-window"), caller, broker, settings)
				if err == nil && count != 2 {
					err = fmt.Errorf("recorded %d production deploys, want 2", count)
				}
				answered <- err
			}()
			requireDeployProjectWait(t, pool, holder, pid, answered)
			select {
			case event := <-published:
				t.Fatalf("production deploy published before commit: %+v", event)
			default:
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "record production deploys after their project owner is released", answered); err != nil {
				t.Fatal(err)
			}
			var recorded []displaymodel.Deploy
			for _, run := range []int64{100, 200} {
				deploy, err := scanDeploy(pool.QueryRow(ctx, `select `+deployColumns+` from deploys where source = 'delivery_run' and run_id = $1`, run))
				if err != nil || deploy.RunID == nil || *deploy.RunID != run || deploy.Commit != fmt.Sprintf("%040d", run) {
					t.Fatalf("run %d deploy = %+v, %v", run, deploy, err)
				}
				recorded = append(recorded, deploy)
			}
			requireDeployProjectEvents(t, pool, after, recorded...)
			for range 4 {
				event := testwait.Receive(t, "publish the committed production deploy event", published)
				if event.Type != DeployWrittenEventType {
					t.Fatalf("published production deploy event = %+v", event)
				}
			}
			var claimed bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from applied_deliveries where delivery_id = 'project-owner-window' and effect = $1)`, effectDeployRecorded).Scan(&claimed); err != nil || !claimed {
				t.Fatalf("production deploy claim = %t, %v; want true", claimed, err)
			}
			if count, err := RecordProductionDeploys(withDeliveryID(ctx, "project-owner-window"), caller, broker, settings); err != nil || count != 0 {
				t.Fatalf("repeat production pass = %d, %v; want 0", count, err)
			}
			requireDeployProjectEvents(t, pool, after, recorded...)
		})
	}
}
