//go:build testhooks

package issuelists_test

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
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
