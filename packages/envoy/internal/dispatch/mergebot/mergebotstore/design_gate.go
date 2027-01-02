package mergebotstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Store) TaskDesignReady(ctx context.Context, issue, repo string, number int, headBranch string) (taskForm, legion, ready bool, err error) {
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var readErr error
		taskForm, legion, ready, readErr = workflowstore.TaskDesignReady(ctx, tx, issue, repo, number, headBranch)
		return readErr
	})
	return
}

func (s *Store) DesignGate(ctx context.Context, issue string) (open *bool, published, openPresent bool, err error) {
	err = s.pool.QueryRow(ctx, `select open,open_present from design_gate_publications where issue=$1`, issue).Scan(&open, &openPresent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, false, nil
	}
	return open, err == nil, openPresent, err
}
