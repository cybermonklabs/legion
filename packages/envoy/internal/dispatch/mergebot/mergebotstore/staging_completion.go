package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (s *Store) RecordStagingCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	if run <= 0 {
		return false, errors.New("completion observation needs a selected run")
	}
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes set completed_at=now() where repo=$1 and staging=$2 and n=$3 and run=$4 and sent_at is not null and completed_at is null`, repo, id, n, run)
		return tag.RowsAffected() == 1, err
	})
}

// RecordStagingResult keeps the evidence for the exact completed push until readiness is decided.
func (s *Store) RecordStagingResult(ctx context.Context, repo string, id uuid.UUID, n int, run int64, result mergebot.StagingRunResult) (bool, error) {
	if run <= 0 || result.State != mergebot.RunGreen && result.State != mergebot.RunRed {
		return false, errors.New("staging evidence needs a terminal result for a selected run")
	}
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes set terminal_result=$5
			where repo=$1 and staging=$2 and n=$3 and run=$4 and completed_at is not null and terminal_result is null`,
			repo, id, n, run, result)
		return tag.RowsAffected() == 1, err
	})
}
