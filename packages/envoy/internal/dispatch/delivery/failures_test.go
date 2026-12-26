package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/ordertest"
)

func TestIsSummaryOrGuardJob(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want bool
	}{
		{"verdict", true},
		{"Verdict", true},
		{"ci-verdict", true},
		{"weekly-review / page-oncall", true},
		{"Notify-Slack", true},
		{"flow / build-recovered", true},
		{"flow / rerun-refusal", true},
		{"notify", false},
		{"ci-verdict-summary", false},
		{"build", false},
		{"widgets-release / widgets-release", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := deliverydata.IsSummaryOrGuardJob(tt.name); got != tt.want {
				t.Errorf("IsSummaryOrGuardJob(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}

func TestRootFailingJob(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("picks earliest-finishing non-guard failed job over a later one", func(t *testing.T) {
		jobs := []deliverydata.DeliveryRunJob{
			{Name: "build", Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base.Add(2 * time.Hour))},
			{Name: "lint", Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base.Add(1 * time.Hour))},
			{Name: "verdict", Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base)},
		}
		got := deliverydata.RootFailingJob(jobs)
		if got == nil || got.Name != "lint" {
			t.Fatalf("expected lint (earliest non-guard), got %+v", got)
		}
	})

	t.Run("falls back to the earliest-finishing guard job when every failed job is a guard job", func(t *testing.T) {
		jobs := []deliverydata.DeliveryRunJob{
			{Name: "Notify-Slack", Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base.Add(time.Hour))},
			{Name: "verdict", Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base)},
		}
		got := deliverydata.RootFailingJob(jobs)
		if got == nil || got.Name != "verdict" {
			t.Fatalf("expected verdict (earliest guard job), got %+v", got)
		}
	})

	t.Run("returns nil for a run with no failed job", func(t *testing.T) {
		jobs := []deliverydata.DeliveryRunJob{
			{Name: "build", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)},
		}
		if got := deliverydata.RootFailingJob(jobs); got != nil {
			t.Fatalf("expected nil, got %+v", got)
		}
	})

	t.Run("ignores non-failed jobs' timing entirely", func(t *testing.T) {
		jobs := []deliverydata.DeliveryRunJob{
			{Name: "quick-success", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)},
			{Name: "slow-failure", Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base.Add(time.Hour))},
		}
		got := deliverydata.RootFailingJob(jobs)
		if got == nil || got.Name != "slow-failure" {
			t.Fatalf("expected slow-failure (the only failed job), got %+v", got)
		}
	})
}

func jobNames(jobs []deliverydata.DeliveryRunJob) []string {
	names := make([]string, len(jobs))
	for i, job := range jobs {
		names[i] = job.Name
	}
	return names
}

func TestAFailedRunReadsTheSameInEveryListingOrder(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	t.Run("failed jobs started and finished together", func(t *testing.T) {
		jobs := []deliverydata.DeliveryRunJob{
			{Name: "setup", StartedAt: new(base), CompletedAt: new(base.Add(6 * time.Minute)), Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
			{Name: "lint", StartedAt: new(base.Add(time.Minute)), CompletedAt: new(base.Add(5 * time.Minute)), Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
			{Name: "build", StartedAt: new(base.Add(time.Minute)), CompletedAt: new(base.Add(5 * time.Minute)), Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
			{Name: "verdict", StartedAt: new(base.Add(2 * time.Minute)), CompletedAt: new(base.Add(3 * time.Minute)), Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
			{Name: "unit", Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
			{Name: "deploy", StartedAt: new(base), CompletedAt: new(base.Add(time.Minute)), Conclusion: new(deliverydata.DeliveryJobConclusionSuccess)},
		}
		wantFailed := []string{"setup", "build", "lint", "verdict", "unit"}
		ordertest.EveryOrder(jobs, func(listed []deliverydata.DeliveryRunJob) {
			if got := jobNames(deliverydata.FailedJobs(listed)); !slices.Equal(got, wantFailed) {
				t.Fatalf("FailedJobs of jobs listed %q = %q, want %q", jobNames(listed), got, wantFailed)
			}
			if got := deliverydata.RootFailingJob(listed); got == nil || got.Name != "build" {
				t.Fatalf("RootFailingJob of jobs listed %q = %+v, want build, the first by name of the two finishing first", jobNames(listed), got)
			}
		})
	})
	t.Run("no failed job has finished", func(t *testing.T) {
		jobs := []deliverydata.DeliveryRunJob{
			{Name: "integration", Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
			{Name: "e2e", Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
			{Name: "smoke", Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
		}
		ordertest.EveryOrder(jobs, func(listed []deliverydata.DeliveryRunJob) {
			if got := deliverydata.RootFailingJob(listed); got == nil || got.Name != "e2e" {
				t.Fatalf("RootFailingJob of jobs listed %q = %+v, want e2e, the first by name", jobNames(listed), got)
			}
		})
	})
}

func TestFailedJobsKeepsATimedOutJob(t *testing.T) {
	t.Parallel()
	jobs := []deliverydata.DeliveryRunJob{
		{Name: "compile", Conclusion: new(deliverydata.DeliveryJobConclusionTimedOut)},
		{Name: "test", Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
		{Name: "upload", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess)},
	}
	if got, want := jobNames(deliverydata.FailedJobs(jobs)), []string{"compile", "test"}; !slices.Equal(got, want) {
		t.Errorf("failed jobs = %q, want %q: timed_out is in the contract's failure class", got, want)
	}
	if got := deliverydata.RootFailingJob(jobs[:1]); got == nil || got.Name != "compile" {
		t.Errorf("root failing job of a timed-out compile = %+v, want compile", got)
	}
}
