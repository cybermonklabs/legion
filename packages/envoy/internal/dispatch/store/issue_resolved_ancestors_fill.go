package store

import (
	"context"
	"errors"
	"time"
)

// ErrIssueResolvedAncestorsProgressGone means the ancestry fill's progress row or table is gone.
// The boot loop stops on this sentinel instead of retrying a record that cannot return by itself.
var ErrIssueResolvedAncestorsProgressGone = errors.New("the issue_resolved ancestors fill has no progress row to read")

// IssueResolvedAncestorsBatch is the number of issues an ancestry fill transaction recomputes.
// Each batch holds priority_members_lock before the progress row, as CursorFill requires. This
// size is independent of IssueResolvedBatch so lock-hold measurements can tune this fill alone.
const IssueResolvedAncestorsBatch = 500

var (
	issueResolvedAncestorsBatchSize     = IssueResolvedAncestorsBatch
	issueResolvedAncestorsProgressEvery = 30 * time.Second
)

const (
	issueResolvedAncestorsFillBeganLine    = "dispatch: the issue_resolved ancestors fill began"
	issueResolvedAncestorsFillWaitingLine  = "dispatch: the issue_resolved ancestors fill is waiting for transactions older than the migration"
	issueResolvedAncestorsFillFillingLine  = "dispatch: the issue_resolved ancestors fill is filling"
	issueResolvedAncestorsFillFinishedLine = "dispatch: the issue_resolved ancestors fill finished"
	issueResolvedAncestorsFillNothingLine  = "dispatch: the issue_resolved ancestors fill has nothing to do: every issue stored before this release has its ancestors"
)

// IssueResolvedAncestorsFill writes the ancestry of rows stored before migration 20261208100000.
// Its own progress migration 20261208100001 commits after the recompute replacement, so the xid
// barrier waits past transactions that could still have used the old function. It neither resets
// nor reuses IssueResolvedFill's completion record.
var IssueResolvedAncestorsFill = CursorFill{
	name: "issue_resolved ancestors", table: "issue_resolved_ancestors_fill", article: "an",
	gone:          ErrIssueResolvedAncestorsProgressGone,
	recompute:     `select public.issue_resolved_recompute($1::text[], false)`,
	beganLine:     issueResolvedAncestorsFillBeganLine,
	waitingLine:   issueResolvedAncestorsFillWaitingLine,
	fillingLine:   issueResolvedAncestorsFillFillingLine,
	finishedLine:  issueResolvedAncestorsFillFinishedLine,
	nothingLine:   issueResolvedAncestorsFillNothingLine,
	batchSize:     &issueResolvedAncestorsBatchSize,
	progressEvery: &issueResolvedAncestorsProgressEvery,
}

// IssueResolvedAncestorsFillDone reads this fill's dedicated readiness state without a lock.
func (s *Store) IssueResolvedAncestorsFillDone(ctx context.Context) (bool, error) {
	return IssueResolvedAncestorsFill.Done(ctx, s)
}

// FillIssueResolvedAncestors backfills ancestry in committed keyset batches and resumes from its
// own progress row after a stop. It returns the number of issues this call processed.
func (s *Store) FillIssueResolvedAncestors(ctx context.Context) (int64, error) {
	return IssueResolvedAncestorsFill.Run(ctx, s)
}
