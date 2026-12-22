package delivery

import (
	"slices"
	"testing"
	"time"
)

// TestListRunsNarrowsContainmentToOneBranch: the creation-time listing containment reads passes
// "main", so a successful deploy on another branch never ships a pull request.
func TestListRunsNarrowsContainmentToOneBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	since := time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)
	main, feature, push := "main", "feature/x", "push"
	for _, run := range []DeliveryRun{
		{RunID: 970, HeadBranch: &main, Event: &push},
		{RunID: 971, HeadBranch: &feature, Event: &push},
		{RunID: 972},
	} {
		run.Repo, run.Kind, run.HeadSHA, run.URL = "acme/widgets", DeliveryRunKindDeploy, "abc", "https://github.com/acme/widgets/actions/runs/970"
		run.HeadCommitAt, run.StartedAt = since.Add(time.Duration(run.RunID-969)*time.Minute), since
		if err := UpsertRun(ctx, pool, run); err != nil {
			t.Fatalf("seed run %d: %v", run.RunID, err)
		}
	}
	for _, c := range []struct {
		branch string
		want   []int64
	}{{"main", []int64{970}}, {"", []int64{970, 971, 972}}} {
		runs, err := listRuns(ctx, pool, "acme/widgets", DeliveryRunKindDeploy, c.branch, since)
		if err != nil {
			t.Fatalf("listRuns(%q): %v", c.branch, err)
		}
		var got []int64
		for _, run := range runs {
			if run.RunID >= 970 && run.RunID <= 972 {
				got = append(got, run.RunID)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("listRuns(%q) = %v, want %v", c.branch, got, c.want)
		}
	}
}
