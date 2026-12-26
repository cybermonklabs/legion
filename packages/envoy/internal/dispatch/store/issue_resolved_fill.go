package store

import (
	"context"
	"errors"
)

var ErrIssueResolvedProgressGone = errors.New("the issue_resolved fill has no progress row to read")

const IssueResolvedBatch = 500

const (
	issueResolvedFillBeganLine    = "dispatch: the issue_resolved fill began"
	issueResolvedFillWaitingLine  = "dispatch: the issue_resolved fill is waiting for transactions older than the migration"
	issueResolvedFillFillingLine  = "dispatch: the issue_resolved fill is filling"
	issueResolvedFillFinishedLine = "dispatch: the issue_resolved fill finished"
	issueResolvedFillNothingLine  = "dispatch: the issue_resolved fill has nothing to do: every issue stored before this release has its row"
)

var IssueResolvedFill = CursorFill{
	name: "issue_resolved", table: "issue_resolved_fill", article: "an",
	gone:          ErrIssueResolvedProgressGone,
	doneField:     func(state PriorityFillStates) *bool { return state.IssueResolved },
	recompute:     `select public.issue_resolved_recompute($1::text[], false)`,
	beganLine:     issueResolvedFillBeganLine,
	waitingLine:   issueResolvedFillWaitingLine,
	fillingLine:   issueResolvedFillFillingLine,
	finishedLine:  issueResolvedFillFinishedLine,
	nothingLine:   issueResolvedFillNothingLine,
	batchSize:     IssueResolvedBatch,
	progressEvery: cursorFillProgressEvery,
}

func (s *Store) IssueResolvedFillDone(ctx context.Context) (bool, error) {
	return IssueResolvedFill.Done(ctx, s)
}

func (s *Store) FillIssueResolved(ctx context.Context) (int64, error) {
	return IssueResolvedFill.Run(ctx, s)
}
