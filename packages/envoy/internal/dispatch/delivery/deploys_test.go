package delivery

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/metrics"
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
	seedDeployRunAttempt(t, ctx, pool, 100, new(2), base, base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	pass(1)
	current(fmt.Sprintf("%040d", 100), base.Add(4*time.Hour))
	countEvents(2)
	var attempt *int
	if err := pool.QueryRow(ctx, `select run_attempt from deploys where source = 'delivery_run' and run_id = 100`).Scan(&attempt); err != nil || attempt == nil || *attempt != 2 {
		t.Fatalf("rerun attempt = %v, %v, want 2", attempt, err)
	}
	seedDeployRunAttempt(t, ctx, pool, 100, new(3), base, base.Add(5*time.Hour), DeliveryJobConclusionSuccess)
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
			}}, listedAfterEndNaming(run.RunAttempt)); err != nil {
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
	for name, deploy := range map[string]model.Deploy{"at its own commit": generated, "at another commit": elsewhere} {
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
	broker, registry := events.NewBroker(), metrics.New()
	t.Cleanup(broker.Count(registry, pool))
	counted := func(want int) {
		t.Helper()
		if text := string(registry.Text(events.CommittedMetric)); !strings.Contains(text, fmt.Sprintf("%s{type=\"%s\"} %d\n", events.CommittedMetric, model.DeployWrittenEventType, want)) {
			t.Fatalf("committed deploy.written count = %s; want %d", text, want)
		}
	}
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
		deploy  model.Deploy
		notify  bool
	}
	read := func() []written {
		t.Helper()
		rows, err := pool.Query(ctx, `select project_key, payload, notify from events where type = $1 order by id`, model.DeployWrittenEventType)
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
	appended := func(from int, deploy model.Deploy) {
		t.Helper()
		got := read()
		if len(got) != from+2 {
			t.Fatalf("%d deploy.written events, want %d: %d before and one on each of DLVY and ELSE", len(got), from+2, from)
		}
		counted(from + 2)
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
	stored := func(runID int64) model.Deploy {
		t.Helper()
		deploy, err := scanDeploy(pool.QueryRow(ctx, `select `+deployColumns+` from deploys where source = 'delivery_run' and run_id = $1`, runID))
		if err != nil {
			t.Fatalf("read the deploy of run %d: %v", runID, err)
		}
		return deploy
	}

	route := routeDeploy("renderer", 1)
	route.RecordedBy = model.Actor{Kind: "user", ID: "alice"}
	first, created, err := RecordDeploy(ctx, pool, broker, route)
	if err != nil || !created {
		t.Fatalf("record the route's deploy = created %v, %v; want a new row", created, err)
	}
	appended(0, first)
	payloadcases.RequireNewest(t, pool, "../model/testdata/event_payloads/deploy.written-writer-route-unversioned.json", map[string]any{
		"id": first.ID, "commit": route.Commit, "deployed_at": route.DeployedAt, "recorded_at": first.RecordedAt,
		"recorded_by": map[string]string{"kind": "user", "id": "alice"},
	})
	if _, created, err := RecordDeploy(ctx, pool, broker, route); err != nil || created {
		t.Fatalf("record the route's deploy again = created %v, %v; want the stored row", created, err)
	}
	if got := read(); len(got) != 2 {
		t.Fatalf("a repeat appended deploy.written: %d events, want 2", len(got))
	}
	counted(2)

	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 300, base, base.Add(3*time.Hour), DeliveryJobConclusionSuccess)
	if recorded, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || recorded != 1 {
		t.Fatalf("record production deploys = %d, %v, want 1", recorded, err)
	}
	run := stored(300)
	appended(2, run)
	seedDeployRun(t, ctx, pool, 300, base, base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := pool.Exec(ctx, `update delivery_runs set run_attempt = 2 where repo = $1 and run_id = 300`, deliveryRepo); err != nil {
		t.Fatal(err)
	}
	if recorded, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || recorded != 1 {
		t.Fatalf("record the rerun = %d, %v, want 1", recorded, err)
	}
	rerun := stored(300)
	if rerun.ID != run.ID || !rerun.DeployedAt.Equal(run.DeployedAt) || !rerun.DeployedAt.Equal(base.Add(3*time.Hour)) || attempt(rerun.RunAttempt) != "2" {
		t.Fatalf("the rerun's row is %+v, want row %d moved to attempt 2 with its deploy time %s kept", rerun, run.ID, base.Add(3*time.Hour))
	}
	appended(4, rerun)
	payloadcases.RequireNewest(t, pool, "../model/testdata/event_payloads/deploy.written-writer-delivery-run.json", map[string]any{
		"id": rerun.ID, "repo": deliveryRepo, "program": rerun.Program, "commit": rerun.Commit, "deployed_at": rerun.DeployedAt,
		"run_id": 300, "url": rerun.URL, "recorded_at": rerun.RecordedAt,
	})
	if recorded, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || recorded != 0 {
		t.Fatalf("a pass with nothing new = %d, %v, want 0", recorded, err)
	}
	if got := read(); len(got) != 6 {
		t.Fatalf("a pass with nothing new appended deploy.written: %d events, want 6", len(got))
	}
	counted(6)

	if announced := deployEventsOf(t, ctx, pool); len(announced) != 0 {
		t.Fatalf("control: deploy.recorded announced %v, want none, since no issue checks these programs live", announced)
	}
}

func TestProductionDeploysAreStoredInPartsThatAStoppedPassKeeps(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seed := func(from, to int64) {
		t.Helper()
		for run := from; run <= to; run++ {
			seedDeployRun(t, ctx, pool, run, base, base.Add(time.Duration(run)*time.Minute), DeliveryJobConclusionSuccess)
		}
	}
	run := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	pass := func(wantStored int, wantStopped bool, wantRows int, wantOwed ...int64) {
		t.Helper()
		stored, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
		if stored != wantStored || (err != nil) != wantStopped {
			t.Fatalf("the pass stored %d and ended with %v, want %d stored and a stop: %t", stored, err, wantStored, wantStopped)
		}
		var rows int
		var owed []int64
		if err := pool.QueryRow(ctx, `select count(*), coalesce(array_agg(run_id order by run_id) filter (where fanned_out_at is null), '{}')
			from deploys`).Scan(&rows, &owed); err != nil {
			t.Fatal(err)
		}
		if rows != wantRows || !slices.Equal(owed, wantOwed) {
			t.Fatalf("after the pass %d deploys are stored and the runs %v owe a fan-out, want %d and %v", rows, owed, wantRows, wantOwed)
		}
	}
	const part = productionDeploysOfAPart
	stopAt := func(id int) {
		t.Helper()
		run(fmt.Sprintf(`alter table deploys add constraint stops_the_pass check (run_id <> %d)`, id))
	}
	const first = part + 2
	seed(1, first)
	stopAt(first)
	pass(0, true, 0)
	run(`alter table deploys drop constraint stops_the_pass`)
	pass(first, false, first)
	seed(first+1, first+2*part+1)
	stopAt(first + part + 1)
	pass(part, true, first+part, first+part)
	run(`alter table deploys drop constraint stops_the_pass`)
	pass(part+1, false, first+2*part+1, first+part, first+2*part+1)
	run(`update deploys set fanned_out_at = now()`)
	seed(first+2*part+2, first+3*part+3)
	pass(part+2, false, first+3*part+3, first+3*part+3)
}
