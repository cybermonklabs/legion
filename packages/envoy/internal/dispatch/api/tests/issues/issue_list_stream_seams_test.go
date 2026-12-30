//go:build testhooks

package issues_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	api.QueueIssuesByKeyForTest(batch, keys, moved, &issues)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return issues, nil
}

func hideIssueKeys(t *testing.T, ctx context.Context, served *api.ServerForTest, issues []displaymodel.IssueSummary) {
	t.Helper()
	if !core.ViewerHidesRowsForTest(ctx) {
		return
	}
	ctx, read, err := api.ServerOpenIssueListReadForTest(served, ctx, func(*pgx.Batch) {})
	if err != nil {
		t.Fatalf("open the read that hides the keys of a list's rows: %v", err)
	}
	defer read.Rollback(ctx)
	if err := api.IssueKeySightHideForTest((api.IssueKeySightForTest{}), ctx, read, issues, true); err != nil {
		t.Fatalf("hide the keys of a list's rows: %v", err)
	}
}
