//go:build testhooks

package versions

import (
	"context"
	"fmt"
)

var beforeWriteForTest func(artifactID string)

func beforeWrite(artifactID string) {
	if beforeWriteForTest != nil {
		beforeWriteForTest(artifactID)
	}
}

var beforeFoldForTest func(artifactID string, section int)

// SetBeforeFoldForTest sets the hook that Fold runs after it cut a section and before the transaction that writes it, and
// returns what puts back the hook before it. A test that sets it does not call t.Parallel.
func SetBeforeFoldForTest(hook func(artifactID string, section int)) (restore func()) {
	before := beforeFoldForTest
	beforeFoldForTest = hook
	return func() { beforeFoldForTest = before }
}

func beforeFold(artifactID string, section int) {
	if beforeFoldForTest != nil {
		beforeFoldForTest(artifactID, section)
	}
}

// SweepFinished reports whether the version pass has marked every stored document owed.
func SweepFinished(ctx context.Context, q Querier) (bool, error) {
	var finished bool
	if err := q.QueryRow(ctx, `select finished_at is not null from artifact_version_pass_sweep`).Scan(&finished); err != nil {
		return false, fmt.Errorf("read whether the version pass's sweep has finished: %w", err)
	}
	return finished, nil
}
