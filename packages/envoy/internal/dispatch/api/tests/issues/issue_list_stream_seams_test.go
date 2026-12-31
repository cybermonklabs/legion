//go:build testhooks

package issues_test

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiMoveIssues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func setIssueStreamBlockSize(served *api.ServerForTest, blockSize int) {
	setIssueStreamBlocks(served, blockSize, blockSize)
	setIssueStreamRun(served, blockSize)
}

func setIssueStreamBlocks(served *api.ServerForTest, first, largest int) {
	(*api.ServerIssueStreamBlockSizeForTest(served)), (*api.ServerIssueStreamBlockCapForTest(served)) = first, largest
}

func setIssueStreamRun(served *api.ServerForTest, keys int) {
	(*api.ServerIssueStreamRunForTest(served)) = keys
}

func setIssueStreamBound(served *api.ServerForTest, bound time.Duration) {
	api.ServerDepsForTest(served).IssueStreamBound = bound
}

func setIssueStreamStatementTimeout(served *api.ServerForTest, timeout time.Duration) {
	(*api.ServerIssueStreamStatementTimeoutForTest(served)) = timeout
}

func setIssueStreamBeforeFetch(served *api.ServerForTest, hook func(ctx context.Context, fetch int, tx pgx.Tx) error) {
	(*api.ServerIssueStreamBeforeFetchForTest(served)) = hook
}

func readIssuesByKey(ctx context.Context, tx pgx.Tx, keys []string, moved bool) ([]displaymodel.IssueSummary, error) {
	issues := []displaymodel.IssueSummary{}
	if len(keys) == 0 {
		return issues, nil
	}
	batch := &pgx.Batch{}
	apiMoveIssues.QueueIssuesByKeyForTest(batch, keys, moved, &issues)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return issues, nil
}
