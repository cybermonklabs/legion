package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func plannedPools(t *testing.T, pool *store.Pool) []*store.Pool {
	t.Helper()
	pools := make([]*store.Pool, len(storetest.Plans))
	for i, plan := range storetest.Plans {
		pools[i] = storetest.Planned(t, pool, plan)
	}
	return pools
}

func TestARunsJobsComeBackInOneOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	earlier := started.Add(-time.Minute)
	done := started.Add(10 * time.Minute)
	failure, skipped := DeliveryJobConclusionFailure, DeliveryJobConclusionSkipped
	runs := []int64{810, 811}
	listed := map[string]DeliveryRunJob{}
	for _, job := range []DeliveryRunJob{
		{Name: "test / unit", StartedAt: &started, CompletedAt: &done, Conclusion: &failure},
		{Name: "notify-slack", Conclusion: &skipped},
		{Name: "deploy", StartedAt: &started, CompletedAt: &done, Conclusion: &failure},
		{Name: "setup", StartedAt: &earlier, CompletedAt: &done, Conclusion: &failure},
		{Name: "build", StartedAt: &started, CompletedAt: &done, Conclusion: &failure},
	} {
		listed[job.Name] = job
	}
	listing := []string{"test / unit", "notify-slack", "deploy", "setup", "build"}
	write := func(runID int64, names []string) {
		t.Helper()
		jobs := make([]DeliveryRunJob, len(names))
		for i, name := range names {
			jobs[i] = listed[name]
			jobs[i].Repo, jobs[i].RunID = "acme/widgets", runID
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", runID, nil, jobs, ListedAfterEnd(nil)); err != nil {
			t.Fatalf("write run %d's jobs %v: %v", runID, names, err)
		}
	}
	for _, id := range runs {
		if err := UpsertRun(ctx, pool, changeTestRun(id, DeliveryRunKindDeploy, earlier, earlier)); err != nil {
			t.Fatalf("UpsertRun %d: %v", id, err)
		}
		write(id, listing)
	}
	want := []string{"setup", "build", "deploy", "test / unit", "notify-slack"}
	names := func(jobs []DeliveryRunJob) []string {
		out := make([]string, len(jobs))
		for i, job := range jobs {
			out[i] = job.Name
		}
		return out
	}
	pools := plannedPools(t, pool)
	check := func(when string) {
		t.Helper()
		for i, planned := range pools {
			plan := storetest.Plans[i]
			for _, id := range runs {
				jobs, err := ListRunJobs(ctx, planned, "acme/widgets", id)
				if err != nil {
					t.Fatalf("ListRunJobs %d: %v", id, err)
				}
				if got := names(jobs); !slices.Equal(got, want) {
					t.Errorf("%s, ListRunJobs(%d) under a %s = %q, want %q", when, id, plan, got, want)
				}
			}
			named, err := ListRunJobsForRuns(ctx, planned, "acme/widgets", runs, []string{"test / unit", "deploy", "setup"})
			if err != nil {
				t.Fatalf("ListRunJobsForRuns: %v", err)
			}
			for _, id := range runs {
				if got, want := names(named[id]), []string{"setup", "deploy", "test / unit"}; !slices.Equal(got, want) {
					t.Errorf("%s, ListRunJobsForRuns' run %d under a %s = %q, want %q", when, id, plan, got, want)
				}
			}
		}
	}
	check("as written")
	write(810, []string{"test / unit"})
	write(811, []string{"deploy"})
	check("after a job was written again unchanged")
}

func TestRunsStartedTogetherComeBackInOneOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	from, to := started.Add(-time.Hour), started.Add(time.Hour)
	ids := []int64{903, 901, 902}
	for _, id := range ids {
		if err := UpsertRun(ctx, pool, changeTestRun(id, DeliveryRunKindDeploy, from, started)); err != nil {
			t.Fatalf("UpsertRun %d: %v", id, err)
		}
	}
	want := []int64{901, 902, 903}
	pools := plannedPools(t, pool)
	check := func(when string) {
		t.Helper()
		for i, planned := range pools {
			runs, err := listRunsStartedIn(ctx, planned, "acme/widgets", DeliveryRunKindDeploy, "", "", from, to)
			if err != nil {
				t.Fatalf("listRunsStartedIn: %v", err)
			}
			got := make([]int64, len(runs))
			for j, run := range runs {
				got[j] = run.RunID
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, listRunsStartedIn under a %s = %v, want %v", when, storetest.Plans[i], got, want)
			}
		}
	}
	check("as written")
	if err := UpsertRun(ctx, pool, changeTestRun(901, DeliveryRunKindDeploy, from, started)); err != nil {
		t.Fatalf("UpsertRun 901 again: %v", err)
	}
	check("after a run was written again unchanged")
}
