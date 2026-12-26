package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	noProductionJobWarning = "dispatch delivery: a successfully concluded run has no job matching the configured production_job_names -- it will never count as a deploy"
	noApplyStepWarning     = "dispatch delivery: a run's production job succeeded but lists no step named the configured production_apply_step_name -- it will never count as a deploy"
)

func seedConcludedDeploy(t *testing.T, ctx context.Context, pool *store.Pool, id int64, branch string, completed time.Time, job deliverydata.DeliveryRunJob) {
	t.Helper()
	run := changeTestRun(id, deliverydata.DeliveryRunKindDeploy, completed.Add(-time.Hour), completed.Add(-30*time.Minute))
	run.CompletedAt, run.Conclusion, run.HeadBranch = &completed, new(deliverydata.DeliveryRunConclusionSuccess), &branch
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("seed run %d: %v", id, err)
	}
	job.Repo, job.RunID, job.CompletedAt, job.Conclusion = "acme/widgets", id, &completed, new(deliverydata.DeliveryJobConclusionSuccess)
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, nil, []deliverydata.DeliveryRunJob{job}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("seed run %d's job: %v", id, err)
	}
}

func deployWarnings(t *testing.T, log *bytes.Buffer) []string {
	t.Helper()
	warned := []string{}
	for line := range strings.Lines(log.String()) {
		var entry struct {
			Level, Msg string
			RunID      int64    `json:"run_id"`
			Seen       []string `json:"job_names_seen"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		switch {
		case entry.Level == "WARN" && entry.Msg == noProductionJobWarning:
			warned = append(warned, fmt.Sprintf("%d no job, saw %v", entry.RunID, entry.Seen))
		case entry.Level == "WARN" && entry.Msg == noApplyStepWarning:
			warned = append(warned, fmt.Sprintf("%d no step", entry.RunID))
		}
	}
	slices.Sort(warned)
	return warned
}

func TestAReconcileWarnsOnceOfAConcludedRunWithNoProductionJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	now := time.Now().UTC().Truncate(time.Second)
	settled := now.Add(-2 * ReconcileInterval)
	renamed := deliverydata.DeliveryRunJob{Name: "release / release"}
	seedConcludedDeploy(t, ctx, pool, 501, "main", settled, renamed)
	seedConcludedDeploy(t, ctx, pool, 502, "main", settled, deliverydata.DeliveryRunJob{Name: seededProduction.JobNames[0]})
	seedConcludedDeploy(t, ctx, pool, 503, "try-a-release", settled, renamed)
	seedConcludedDeploy(t, ctx, pool, 504, "main", now, renamed)

	fake := newFakeGitHub(t)
	noRuns(t, fake)
	var log bytes.Buffer
	process := func() *Reconcile {
		reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
		reconcile.log = slog.New(slog.NewJSONHandler(&log, nil))
		return reconcile
	}
	first, second := process(), process()
	first.runOnce(ctx)
	want := []string{"501 no job, saw [release / release]"}
	if got := deployWarnings(t, &log); !reflect.DeepEqual(got, want) {
		t.Fatalf("one pass warned %q, want %q: not of run 502, whose production job matches, of run 503, off main, "+
			"or of run 504, which completed within the last reconcile interval", got, want)
	}
	first.runOnce(ctx)
	second.runOnce(ctx)
	if got := deployWarnings(t, &log); !reflect.DeepEqual(got, want) {
		t.Fatalf("after a second pass and a pass of a second process the warnings are %q, want %q once", got, want)
	}
}

func TestAReconcileWarnsAgainUnderAChangedConfiguration(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	step := "Run ./.github/actions/apply"
	now := time.Now().UTC().Truncate(time.Second)
	settled := now.Add(-2 * ReconcileInterval)
	seedConcludedDeploy(t, ctx, pool, 501, "main", settled, deliverydata.DeliveryRunJob{Name: "release / release"})
	seedConcludedDeploy(t, ctx, pool, 502, "main", settled, deliverydata.DeliveryRunJob{Name: seededProduction.JobNames[0], ApplyStep: &step})

	var log bytes.Buffer
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(&log, nil))
	warn := func(names ...string) {
		t.Helper()
		settings.ProductionJobNames, settings.ProductionApplyStepName = names, &step
		stored, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"})
		if err != nil {
			t.Fatalf("configure %v: %v", names, err)
		}
		for range 2 {
			if err := reconcile.warnOfRunsThatCountAsNoDeploy(ctx, stored, now); err != nil {
				t.Fatalf("judge the runs under %v: %v", names, err)
			}
		}
	}
	warn(seededProduction.JobNames[0])
	want := []string{"501 no job, saw [release / release]", "502 no step"}
	if got := deployWarnings(t, &log); !reflect.DeepEqual(got, want) {
		t.Fatalf("the first configuration warned %q, want %q", got, want)
	}
	warn(seededProduction.JobNames[0], "deploy / deploy")
	want = []string{want[0], want[0], want[1], want[1]}
	if got := deployWarnings(t, &log); !reflect.DeepEqual(got, want) {
		t.Fatalf("a second configuration left the warnings %q, want each run named once under each, %q", got, want)
	}
}
