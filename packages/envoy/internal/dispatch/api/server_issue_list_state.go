package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type serverIssueListState struct {
	issueStreamBlockSize        int
	issueStreamBlockCap         int
	issueStreamStatementTimeout time.Duration
	issueStreamBeforeFetch      func(ctx context.Context, fetch int, tx pgx.Tx) error
	routeStatusBeforeSummaries  func()
}
