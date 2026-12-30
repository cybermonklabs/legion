package delivery

import (
	"testing"
	"time"
)

func TestStoredOnBranchOrdersLegacyAffirmativeAgainstCurrentTipNegative(t *testing.T) {
	t.Parallel()
	const (
		repo, branch = "acme/widgets", "main"
		tip          = "1111111111111111111111111111111111111111"
		commit       = "2222222222222222222222222222222222222222"
	)
	readAt := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		checked time.Time
		want    OnBranchFact
	}{
		{"newer affirmative", readAt.Add(time.Second), OnBranchYes},
		{"simultaneous affirmative", readAt, OnBranchYes},
		{"newer negative", readAt.Add(-time.Second), OnBranchNo},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			mustRecordTip(t, ctx, pool, repo, branch, tip, readAt)
			if err := RecordCommitOnBranch(ctx, pool, repo, branch, commit, false, tip, readAt); err != nil {
				t.Fatalf("record the negative at the current tip: %v", err)
			}
			requireOnBranch(t, ctx, pool, repo, branch, commit, OnBranchNo)
			if _, err := pool.Exec(ctx, releaseBeforeBranchUpsert, repo, branch, commit, true, row.checked); err != nil {
				t.Fatalf("store the affirmative from an ordinary branch compare: %v", err)
			}
			requireOnBranch(t, ctx, pool, repo, branch, commit, row.want)
		})
	}
}
