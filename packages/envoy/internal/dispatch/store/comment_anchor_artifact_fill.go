package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
)

const CommentAnchorArtifactFillBatch = 1000

const commentFillLockRetry = 10 * time.Millisecond

// FillCommentAnchorArtifacts completes the release's keyed anchor projection before serving.
// A conflicting source writer must never wait on a partly acquired fill batch.
func (s *Store) FillCommentAnchorArtifacts(ctx context.Context) (int64, error) {
	return s.fillCommentFacts(ctx, "comment_anchor_artifacts_fill_batch", CommentAnchorArtifactFillBatch, "comment_anchor_artifacts")
}

func (s *Store) fillCommentFacts(ctx context.Context, function string, size int, what string) (int64, error) {
	var passed int64
	for {
		var taken int64
		err := s.Pool.QueryRow(ctx, `select `+function+`($1)`, size).Scan(&taken)
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			if err := s.clk().Sleep(ctx, commentFillLockRetry); err != nil {
				return passed, err
			}
			continue
		}
		if err != nil {
			return passed, fmt.Errorf("fill a batch of %s: %w", what, err)
		}
		if taken == 0 {
			return passed, nil
		}
		passed += taken
		slog.Info("dispatch: "+what+" fill committed a batch", "comments", taken, "passed", passed)
	}
}
