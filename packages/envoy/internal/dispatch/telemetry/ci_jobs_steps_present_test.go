package telemetry_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// stepsPresentVersion is 20261231095710_ci_jobs_steps_present, which records in events.ci_jobs
// whether a job's workflow_job delivery held a list of steps.
const stepsPresentVersion = 20261231095710

// noStepCIJobFields are ciJobFieldsQuery's fields of a completed job, read for its steps, that holds
// no step.
const noStepCIJobFields = "\tcompleted\t1\tGitHub Actions\tmain\t0\t0\t\t\tnull\tnull"

// failedWithNoStep is ciJobDelivery's completed delivery of job id, ended in failure with no step:
// its key steps holds [] where held, and the delivery has no key steps otherwise.
func failedWithNoStep(t *testing.T, id int, held bool) telemetrytest.Publish {
	t.Helper()
	publish := ciJobDelivery(t, id, "completed")
	var body map[string]any
	if err := json.Unmarshal(publish.Body, &body); err != nil {
		t.Fatal(err)
	}
	job, ok := body["workflow_job"].(map[string]any)
	if !ok {
		t.Fatalf("ciJobDelivery's body holds no workflow_job object: %s", publish.Body)
	}
	job["conclusion"] = "failure"
	delete(job, "steps")
	if held {
		job["steps"] = []any{}
	}
	var err error
	if publish.Body, err = json.Marshal(body); err != nil {
		t.Fatal(err)
	}
	return publish
}

// Each job of events.ci_jobs records whether its workflow_job delivery held a list of steps
// (20261231095710_ci_jobs_steps_present). steps_present is 1 for job 82, whose delivery held
// "steps": [], the list of a job that ran no step, and for job 84, whose delivery held three steps;
// 0 for job 83, whose delivery held no key steps; and NULL for job 81, whose delivery held
// "steps": [] but was stored before the migration. The column is Nullable(UInt8) in events.ci_jobs
// and in events.ci_jobs_public, whose columns stay the table's, and legion_reader reads it there.
// The view's other columns read as before the migration. Control: jobs 82 and 83 hold the same
// empty steps, so steps_present alone tells the two apart.
func TestEachCIJobRecordsWhetherItsDeliveryHeldAStepList(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), stepsPresentVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", stepsPresentVersion, err)
	}
	insertBusIn(t, store, failedWithNoStep(t, 81, true))
	if applied := migrateThrough(t, store, stepsPresentVersion); !slices.Equal(applied, []int{stepsPresentVersion}) {
		t.Fatalf("the run after job 81 applied %v, want %d alone", applied, stepsPresentVersion)
	}
	insertBusIn(t, store, failedWithNoStep(t, 82, true), failedWithNoStep(t, 83, false), ciJobDelivery(t, 84, "completed"))

	const present = "SELECT job_id, conclusion, length(steps), ifNull(toString(steps_present), 'null') FROM events.ci_jobs FINAL WHERE repository = 'acme/steps' ORDER BY job_id"
	if got, want := store.Query(t, telemetrytest.Admin, present), "81\tfailure\t0\tnull\n82\tfailure\t0\t1\n83\tfailure\t0\t0\n84\tsuccess\t3\t1"; got != want {
		t.Errorf("events.ci_jobs (job, conclusion, steps, steps_present):\n%s\nwant:\n%s", got, want)
	}
	want := "81" + noStepCIJobFields + "\n82" + noStepCIJobFields + "\n83" + noStepCIJobFields + "\n84" + completedCIJobFields
	if got := store.Query(t, telemetrytest.Admin, ciJobFieldsQuery); got != want {
		t.Errorf("events.ci_jobs' other fields:\n%s\nwant:\n%s", got, want)
	}

	const types = "SELECT table, type FROM system.columns WHERE database = 'events' AND table IN ('ci_jobs', 'ci_jobs_public') AND name = 'steps_present' ORDER BY table"
	if got, want := store.Query(t, telemetrytest.Admin, types), "ci_jobs\tNullable(UInt8)\nci_jobs_public\tNullable(UInt8)"; got != want {
		t.Errorf("steps_present's type (table, type):\n%s\nwant:\n%s", got, want)
	}
	const columns = "SELECT name, type FROM system.columns WHERE database = 'events' AND table = '%s' ORDER BY position"
	if table, view := store.Query(t, telemetrytest.Admin, fmt.Sprintf(columns, "ci_jobs")), store.Query(t, telemetrytest.Admin, fmt.Sprintf(columns, "ci_jobs_public")); view != table {
		t.Errorf("events.ci_jobs_public's columns:\n%s\nwant events.ci_jobs' columns:\n%s", view, table)
	}

	store.GrantReaders(t)
	store.AwaitLaterVisibilityWrite(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", EventID: 1, Visibility: model.ProjectPublic, Repositories: []string{"acme/steps"}},
	}); err != nil {
		t.Fatal(err)
	}
	const public = "SELECT job_id, ifNull(toString(steps_present), 'null') FROM events.ci_jobs_public WHERE repository = 'acme/steps' ORDER BY job_id FORMAT TabSeparated"
	got, err := store.Client(telemetrytest.Reader).Query(t.Context(), public)
	if want := "81\tnull\n82\t1\n83\t0\n84\t1\n"; err != nil || got != want {
		t.Errorf("legion_reader reads events.ci_jobs_public (job, steps_present):\n%s\nerror %v; want:\n%s", got, err, want)
	}
}
