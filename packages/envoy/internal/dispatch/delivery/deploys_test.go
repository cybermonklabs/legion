package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func storeRunDeploy(t *testing.T, ctx context.Context, pool *store.Pool, runID int64, attempt *int, completed time.Time) {
	t.Helper()
	if _, err := pool.Exec(ctx, beforeRunInsert, "acme/widgets", fmt.Sprintf("%040d", runID), completed, runID, attempt, "",
		`{"kind":"system","id":"delivery-timeline"}`, completed); err != nil {
		t.Fatalf("store the deploy of run %d: %v", runID, err)
	}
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
			var item workflowRunItem
			body := fmt.Sprintf(`{"id":700,"head_sha":%q,"head_branch":"main","created_at":"2026-11-20T00:00:00Z"%s}`, fmt.Sprintf("%040d", 700), test.attempt)
			if err := json.Unmarshal([]byte(body), &item); err != nil {
				t.Fatal(err)
			}
			run := fetchedRunFromItem(item)
			if (run.RunAttempt == nil) != (test.want == nil) || test.want != nil && *run.RunAttempt != *test.want {
				t.Fatalf("fetched attempt = %v, want %v", run.RunAttempt, test.want)
			}
			storeRunDeploy(t, ctx, pool, run.RunID, run.RunAttempt, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC))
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

	if announced := deployEventsOf(t, ctx, pool); len(announced) != 0 {
		t.Fatalf("control: deploy.recorded announced %v, want none, since no issue checks this program live", announced)
	}
}
