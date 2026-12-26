package mergebotstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Store) IsLegionPR(ctx context.Context, issue, repo string, number int, headBranch string) (bool, error) {
	return workflowstore.IsLegionPR(ctx, s.pool, issue, repo, number, headBranch)
}

// IssueApproved is the issue workflow snapshot's approval.approved, read as a reader who sees
// every document (mergebot.StagingStore).
func (s *Store) IssueApproved(ctx context.Context, issue string) (bool, error) {
	var approved bool
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		basis, err := workflowstore.ReadWorkflowApprovals(ctx, tx, []string{issue})
		approved = basis[issue].Approved
		return err
	})
	return approved, err
}
