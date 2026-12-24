// Package docs stands in for the server's document service in the judgecarry tree, whose methods
// the walk of the capability route's writes stops at as writes.
package docs

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Service settles the server's documents.
type Service struct {
	pool *pgxpool.Pool
}

// SettleMove settles the documents of the move key names, as SettleIssueDocuments settles those of
// an issue a close closes: it marks the move settled in the moves table.
func (s *Service) SettleMove(ctx context.Context, key string) {
	_, _ = s.pool.Exec(ctx, `update moves set settled = true where key = $1`, key)
}

// LoggedError renders err for a log line.
func LoggedError(err error) slog.Value {
	return slog.AnyValue(err)
}
