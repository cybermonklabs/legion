//go:build testhooks

package delivery_test

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/measures"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const pipelineAt = "2026-10-02T12:00:00Z"

func TestDeliveryPipelineProductionCardMergesJobNames(t *testing.T) {
	t.Parallel()
	const oldName, newName = "widgets-release / widgets-release", "release / release"
	settings := apitest.PipelineSettings()
	settings.ProductionJobNames = []string{oldName, newName}
	started := apitest.PipelineFixtureTime(32, 8, 0)
	pop := *core.NewPipelinePopulationForTest(core.PipelinePopulationFieldsForTest{
		Deploys: delivery.RunsWithJobs{
			Runs: []delivery.DeliveryRun{
				{Repo: "acme/widgets", RunID: 1, StartedAt: started, CompletedAt: new(started.Add(time.Hour)), Conclusion: new(delivery.DeliveryRunConclusionSuccess)},
				{Repo: "acme/widgets", RunID: 2, StartedAt: started, CompletedAt: new(started.Add(time.Hour)), Conclusion: new(delivery.DeliveryRunConclusionSuccess)},
			},
			Jobs: map[int64][]delivery.DeliveryRunJob{
				1: {{Repo: "acme/widgets", RunID: 1, Name: oldName, StartedAt: new(started), CompletedAt: new(started.Add(9 * time.Minute)), Conclusion: new(delivery.DeliveryJobConclusionSuccess)}},
				2: {{Repo: "acme/widgets", RunID: 2, Name: newName, StartedAt: new(started), CompletedAt: new(started.Add(11 * time.Minute)), Conclusion: new(delivery.DeliveryJobConclusionSuccess)}},
			},
		},
	})
	body := core.DeliveryPipelineComputeForTest(settings, pop, apitest.PipelineFixtureTime(32, 12, 0), apitest.PipelineFixtureTime(32, 12, 0))
	if body.ProductionApply.Job != oldName+" or "+newName || body.ProductionApply.Total.N != 2 || body.ProductionApply.Total.Success != 2 {
		t.Fatalf("production_apply = %+v, want two successful results under both names", body.ProductionApply)
	}
}

func TestDeliveryPipelineCardKeysSurviveReorderedCards(t *testing.T) {
	t.Parallel()
	started := apitest.PipelineFixtureTime(32, 8, 0)
	cards := []measures.DeployJobCard{
		{CardID: measures.CardStagingApply, Production: delivery.Production{JobNames: []string{"staging-release / apply"}}},
		{CardID: measures.CardProductionApply, Production: delivery.Production{JobNames: []string{"widgets-release / widgets-release"}}},
		{CardID: measures.CardStagingE2E, Production: delivery.Production{JobNames: []string{"staging-e2e / run"}}},
	}
	timings := measures.DeployJobs(
		[]delivery.DeliveryRun{{RunID: 1, StartedAt: started}},
		map[int64][]delivery.DeliveryRunJob{1: {
			{Name: "staging-e2e / run", StartedAt: new(started), CompletedAt: new(started.Add(4 * time.Minute)), Conclusion: new(delivery.DeliveryJobConclusionSuccess)},
			{Name: "staging-release / apply", StartedAt: new(started), CompletedAt: new(started.Add(7 * time.Minute)), Conclusion: new(delivery.DeliveryJobConclusionSuccess)},
			{Name: "widgets-release / widgets-release", StartedAt: new(started), CompletedAt: new(started.Add(9 * time.Minute)), Conclusion: new(delivery.DeliveryJobConclusionSuccess)},
		}},
		cards,
		measures.ShownDays(apitest.PipelineFixtureTime(32, 12, 0)),
	)
	stagingE2E := core.OptionalDeployJobTimingForTest(timings, measures.CardStagingE2E)
	stagingApply := core.OptionalDeployJobTimingForTest(timings, measures.CardStagingApply)
	production := timings[measures.CardProductionApply]
	if stagingE2E == nil || stagingE2E.Job != "staging-e2e / run" {
		t.Fatalf("staging_e2e = %+v, want its card's timing", stagingE2E)
	}
	if stagingApply == nil || stagingApply.Job != "staging-release / apply" {
		t.Fatalf("staging_apply = %+v, want its card's timing", stagingApply)
	}
	if production.Job != "widgets-release / widgets-release" {
		t.Fatalf("production_apply = %+v, want its card's timing", production)
	}
}

func getDeliveryPipeline(t *testing.T, database *store.Store, query string) (map[string]any, core.DeliveryPipelineResponseForTest) {
	t.Helper()
	return testserver.DecodeDeliveryBody[map[string]any](t, database, core.DeliveryLivePipelineForTest, query),
		testserver.DecodeDeliveryBody[core.DeliveryPipelineResponseForTest](t, database, core.DeliveryLivePipelineForTest, query)
}

func TestGetDeliveryPipelineComputesTheFixture(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPipelineFixture(t, database, apitest.PipelineSettings())
	pool := database.Pool

	for _, pr := range []struct {
		number          int
		created, merged time.Time
	}{
		{11, apitest.PipelineFixtureTime(32, 7, 0), apitest.PipelineFixtureTime(32, 7, 10)},
		{12, apitest.PipelineFixtureTime(32, 9, 0), apitest.PipelineFixtureTime(32, 10, 0)},
	} {
		if err := delivery.UpsertPullRequest(t.Context(), pool, delivery.DeliveryPullRequest{
			Repo: "acme/widgets", Number: pr.number, Title: "feat", Author: "octocat",
			URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(pr.number), CreatedAt: new(pr.created), MergedAt: new(pr.merged),
			Additions: new(1), Deletions: new(0),
		}); err != nil {
			t.Fatalf("seed PR %d: %v", pr.number, err)
		}
	}
	deliverytest.ShipAsALinearHistory(t, pool)
	recordDeployBefore(t, pool, "acme/widgets", apitest.PipelineFixtureTime(32, 6, 0))

	raw, body := getDeliveryPipeline(t, database, "at="+pipelineAt)
	if want := []string{"2026-09-26", "2026-09-27", "2026-09-28", "2026-09-29", "2026-09-30", "2026-10-01", "2026-10-02"}; strings.Join(body.Days, ",") != strings.Join(want, ",") {
		t.Fatalf("days = %v, want %v", body.Days, want)
	}
	today := body.PRChecks.Run.Days[6]
	if today.N != 2 || today.Failure != 2 || today.Cancelled != 1 {
		t.Errorf("pr_checks.run.days[6] = %+v, want n 2, failure 2, cancelled 1 (the merge_group run uncounted)", today.Cell)
	}
	if len(body.PRChecks.SlowestJobs) == 0 || body.PRChecks.SlowestJobs[0].Name != "build / unit" {
		t.Errorf("pr_checks.slowest_jobs = %+v, want build / unit first", body.PRChecks.SlowestJobs)
	}
	if len(body.PRChecks.FailingJobs) != 2 {
		t.Fatalf("pr_checks.failing_jobs = %+v, want build / unit and lint", body.PRChecks.FailingJobs)
	}
	failing := body.PRChecks.FailingJobs[0]
	if failing.Name != "build / unit" || failing.Failures != 2 || failing.Results != 3 ||
		!failing.LastFailedAt.Equal(apitest.PipelineFixtureTime(32, 10, 30)) || failing.LastRunURL != "https://github.com/acme/widgets/actions/runs/2" {
		t.Errorf("pr_checks.failing_jobs[0] = %+v, want {build / unit, 2, 3, 2026-10-02T10:30:00Z, run 2}", failing)
	}
	if body.StagingE2E == nil {
		t.Fatal("staging_e2e = null, want its timing")
	}
	if e2e := body.StagingE2E.Days[6]; e2e.N != 2 || e2e.MedianMinutes == nil || *e2e.MedianMinutes != 55 || e2e.Cancelled != 1 {
		t.Errorf("staging_e2e.days[6] = %+v, want n 2, median 55, cancelled 1 (the workflow_dispatch and feature/x runs excluded)", e2e.Cell)
	}
	if body.StagingE2E.Job != "staging-e2e / run" {
		t.Errorf("staging_e2e.job = %q", body.StagingE2E.Job)
	}
	if body.StagingApply == nil || body.StagingApply.Days[6].N != 3 {
		t.Errorf("staging_apply = %+v, want n 3 today", body.StagingApply)
	}
	if production := body.ProductionApply.Total; production.N != 1 || production.Success != 1 {
		t.Errorf("production_apply.total = %+v, want n 1 (the feature/x run's success excluded)", production)
	}
	if merge := body.MergeToProduction.Days[6]; merge.N != 1 || merge.MaxMinutes == nil || math.Abs(*merge.MaxMinutes-119) > 1e-9 {
		t.Errorf("merge_to_production.days[6] = %+v, want n 1, max 119", merge.LeadTimeCell)
	}
	if opened := body.OpenedToMerge.Total; opened.N != 2 || opened.MedianMinutes == nil || math.Abs(*opened.MedianMinutes-35) > 1e-9 {
		t.Errorf("opened_to_merge.total = %+v, want n 2, median 35", opened)
	}
	if body.Targets.MergeToProductionMinutes != 45 || body.Targets.OpenedToMergeMedianMinutes != 60 {
		t.Errorf("targets = %+v, want the measures' DefaultTargets", body.Targets)
	}
	if _, ok := raw["freshness"]; !ok {
		t.Error("no freshness")
	}

	settings := apitest.PipelineSettings()
	settings.StagingE2EJobName = nil
	if _, err := delivery.PutSettings(t.Context(), pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("clear staging_e2e_job_name: %v", err)
	}
	raw, without := getDeliveryPipeline(t, database, "at="+pipelineAt)
	if value, present := raw["staging_e2e"]; !present || value != nil {
		t.Errorf("staging_e2e = %#v (present %v), want null", value, present)
	}
	if without.StagingApply == nil || without.StagingApply.Days[6].N != 3 || without.ProductionApply.Total.N != 1 ||
		without.PRChecks.Run.Days[6].N != 2 || len(without.PRChecks.FailingJobs) != 2 {
		t.Errorf("the rest changed: %+v", without)
	}
}

// If this test fails because it is brittle, delete it.
func TestGetDeliveryPipelineAnswersEmptyListsAsArrays(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedMeasuresSettings(t, database)
	text := string(testserver.ReadDeliveryBody(t, database, core.DeliveryLivePipelineForTest, "at="+pipelineAt))
	for _, want := range []string{`"slowest_jobs":[]`, `"failing_jobs":[]`, `"staging_e2e":null`, `"staging_apply":null`} {
		if !strings.Contains(text, want) {
			t.Errorf("body lacks %s: %s", want, text)
		}
	}
}
