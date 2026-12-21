package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// serverIssueListState holds the streamed issue listing's test overrides.
type serverIssueListState struct {
	// issueStreamBlockSize overrides defaultIssueStreamBlockSize, the number of rows fetched per
	// cursor block in streamIssues; zero keeps defaultIssueStreamBlockSize (500). Only a test
	// sets it so a short list spans several blocks or to measure block sizes.
	issueStreamBlockSize int
	// issueStreamStatementTimeout overrides defaultIssueStreamStatementTimeout (30 s), the
	// statement_timeout set locally on the streamed listing's transaction; zero keeps 30 s. Only
	// a test sets it short to prove a fetch past statement_timeout ends the stream as a fault.
	issueStreamStatementTimeout time.Duration
	// issueStreamBuffered sends unpaged GET /api/v1/issues listings down the buffered base path
	// (readIssueListing + WriteJSON) instead of streaming; false on every deployed server. Only
	// a test sets it for the buffered heap control and byte-for-byte stream comparison.
	issueStreamBuffered bool
	// issueStreamBeforeFetch runs right before each FETCH FORWARD (1-based fetch) in
	// streamIssues, inside the stream's transaction; nil on every deployed server. Only a test
	// sets it to hold a fetch, terminate the backend, or trigger a timeout between fetches.
	issueStreamBeforeFetch func(ctx context.Context, fetch int, tx pgx.Tx) error
	// routeStatusBeforeSummaries runs in each /api/v2 issue-list read filtered by route_status
	// once it has read its candidates and before it reads its page's summaries; nil on every
	// deployed server. Only a test sets it, to write to the listed issues between the two reads.
	routeStatusBeforeSummaries func()
}
