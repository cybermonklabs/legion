package mergebotstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func (s *Store) IsLegionPR(ctx context.Context, issue, repo string, number int, headBranch string) (bool, error) {
	return workflowstore.IsLegionPR(ctx, s.pool, issue, repo, number, headBranch)
}

func (s *Store) TaskDesignReady(ctx context.Context, issue string) (taskForm, ready bool, err error) {
	return workflowstore.TaskDesignReady(ctx, s.pool, issue)
}

func (s *Store) DesignGate(ctx context.Context, issue string) (open *bool, published, openPresent bool, err error) {
	err = s.pool.QueryRow(ctx, `select open,open_present from design_gate_publications where issue=$1`, issue).Scan(&open, &openPresent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, false, nil
	}
	return open, err == nil, openPresent, err
}
