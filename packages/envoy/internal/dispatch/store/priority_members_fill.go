package store

import (
	"context"
	"errors"
	"time"
)

// ErrPriorityMembersProgressGone is the progress row 20261203101734 creates for the
// priority_members fill not being there to read: the row absent from the table, or the table
// absent from the database. Every read of that row wraps Postgres's own error in this sentinel so
// the boot loop (api.RunPriorityMembersFill) stops for good rather than retrying forever.
var ErrPriorityMembersProgressGone = errors.New("the priority_members fill has no progress row to read")

// PriorityMembersBatch is how many issues one transaction of FillPriorityMembers recomputes.
// Each batch takes the shared advisory transaction lock, reads the cursor row for update,
// recomputes priority_members for at most this many issues in key order, and advances the cursor.
// At 500 issues per batch, production's ~17,646 issues finish in ~36 short transactions, each
// holding the advisory lock for milliseconds so concurrent writers wait at most one batch.
const PriorityMembersBatch = 500

// priorityMembersBatchSize is the batch size FillPriorityMembers uses, and
// priorityMembersProgressEvery how often a running fill logs where it has got to. They are
// variables only so a test can force multi-batch passes over a small fixture and observe progress
// lines without seeding a large deployment (setCursorFillPace).
var (
	priorityMembersBatchSize     = PriorityMembersBatch
	priorityMembersProgressEvery = 30 * time.Second
)

const (
	priorityMembersFillBeganLine    = "dispatch: the priority_members fill began"
	priorityMembersFillWaitingLine  = "dispatch: the priority_members fill is waiting for transactions older than the migration"
	priorityMembersFillFillingLine  = "dispatch: the priority_members fill is filling"
	priorityMembersFillFinishedLine = "dispatch: the priority_members fill finished"
	priorityMembersFillNothingLine  = "dispatch: the priority_members fill has nothing to do: every issue stored before this release has its membership"
)

// priorityMembersFill populates priority_members for every issue stored before migrations
// 20261203101732 and 20261203101733 installed their triggers, recording its progress in the row
// 20261203101734 creates, strictly after both trigger migrations committed.
var priorityMembersFill = cursorFill{
	name: "priority_members", table: "priority_members_fill", article: "a",
	gone:          ErrPriorityMembersProgressGone,
	recompute:     `select public.priority_members_recompute($1::text[], null, false)`,
	beganLine:     priorityMembersFillBeganLine,
	waitingLine:   priorityMembersFillWaitingLine,
	fillingLine:   priorityMembersFillFillingLine,
	finishedLine:  priorityMembersFillFinishedLine,
	nothingLine:   priorityMembersFillNothingLine,
	batchSize:     &priorityMembersBatchSize,
	progressEvery: &priorityMembersProgressEvery,
}

// PriorityMembersFillDone answers whether the priority_members boot fill has recorded itself
// finished. It reads the table's one row and takes no lock.
func (s *Store) PriorityMembersFillDone(ctx context.Context) (bool, error) {
	return priorityMembersFill.done(ctx, s)
}

// FillPriorityMembers populates priority_members for every issue stored before its triggers, and
// answers how many issues its own batches processed (cursorFill.run says how it waits and
// batches).
func (s *Store) FillPriorityMembers(ctx context.Context) (int64, error) {
	return priorityMembersFill.run(ctx, s)
}
