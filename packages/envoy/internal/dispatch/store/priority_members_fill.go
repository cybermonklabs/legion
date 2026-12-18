package store

import (
	"context"
	"errors"
)

// ErrPriorityMembersProgressGone is the progress row 20261203101734 creates for the
// priority_members fill not being there to read: the row absent from the table, or the table
// absent from the database. Every read of that row wraps Postgres's own error in this sentinel so
// the boot loop (api.RunPriorityMembersFill) stops for good rather than retrying forever.
var ErrPriorityMembersProgressGone = errors.New("the priority_members fill has no progress row to read")

// ErrPriorityMembersFieldsProgressGone is ErrPriorityMembersProgressGone for the progress row
// 20261206010102 creates for the fill of the fields priority_members stores
// (FillPriorityMembersFields), which api.RunPriorityMembersFieldsFill stops on for good.
var ErrPriorityMembersFieldsProgressGone = errors.New("the priority_members fields fill has no progress row to read")

// ErrPriorityMembersOrderProgressGone is ErrPriorityMembersProgressGone for the progress row
// 20261206095644 creates for the fill of the rank and the creation time priority_members stores
// (FillPriorityMembersOrder), which api.RunPriorityMembersOrderFill stops on for good.
var ErrPriorityMembersOrderProgressGone = errors.New("the priority_members order fill has no progress row to read")

// ErrPriorityMembersChainProgressGone is ErrPriorityMembersProgressGone for the progress row
// 20261218171511 creates for the fill of the chains of projects priority_members stores
// (FillPriorityMembersChain), which api.RunPriorityMembersChainFill stops on for good.
var ErrPriorityMembersChainProgressGone = errors.New("the priority_members chain fill has no progress row to read")

// PriorityMembersBatch is how many issues one transaction of FillPriorityMembers recomputes.
// Each batch takes the advisory transaction lock every writer of priority_members takes, exclusive,
// reads the cursor row for update, recomputes priority_members for at most this many issues in key
// order, and advances the cursor.
// At 500 issues per batch, production's ~17,646 issues finish in ~36 short transactions, each
// holding the advisory lock for milliseconds so concurrent writers wait at most one batch.
// FillPriorityMembersFields, FillPriorityMembersOrder and FillPriorityMembersChain take batches of
// the same size.
const PriorityMembersBatch = 500

const (
	priorityMembersFillBeganLine    = "dispatch: the priority_members fill began"
	priorityMembersFillWaitingLine  = "dispatch: the priority_members fill is waiting for transactions older than the migration"
	priorityMembersFillFillingLine  = "dispatch: the priority_members fill is filling"
	priorityMembersFillFinishedLine = "dispatch: the priority_members fill finished"
	priorityMembersFillNothingLine  = "dispatch: the priority_members fill has nothing to do: every issue stored before this release has its membership"

	priorityMembersFieldsFillBeganLine    = "dispatch: the priority_members fields fill began"
	priorityMembersFieldsFillWaitingLine  = "dispatch: the priority_members fields fill is waiting for transactions older than the migration"
	priorityMembersFieldsFillFillingLine  = "dispatch: the priority_members fields fill is filling"
	priorityMembersFieldsFillFinishedLine = "dispatch: the priority_members fields fill finished"
	priorityMembersFieldsFillNothingLine  = "dispatch: the priority_members fields fill has nothing to do: every row stored before this release has its issue's fields"

	priorityMembersOrderFillBeganLine    = "dispatch: the priority_members order fill began"
	priorityMembersOrderFillWaitingLine  = "dispatch: the priority_members order fill is waiting for transactions older than the migration"
	priorityMembersOrderFillFillingLine  = "dispatch: the priority_members order fill is filling"
	priorityMembersOrderFillFinishedLine = "dispatch: the priority_members order fill finished"
	priorityMembersOrderFillNothingLine  = "dispatch: the priority_members order fill has nothing to do: every row stored before this release has its issue's rank and creation time"

	priorityMembersChainFillBeganLine    = "dispatch: the priority_members chain fill began"
	priorityMembersChainFillWaitingLine  = "dispatch: the priority_members chain fill is waiting for transactions older than the migration"
	priorityMembersChainFillFillingLine  = "dispatch: the priority_members chain fill is filling"
	priorityMembersChainFillFinishedLine = "dispatch: the priority_members chain fill finished"
	priorityMembersChainFillNothingLine  = "dispatch: the priority_members chain fill has nothing to do: every row stored before this release has its chain"
)

// PriorityMembersFill is the fill of the membership: it writes the rows of every issue and
// relation stored before migrations 20261203101732 and 20261203101733 installed their triggers,
// through priority_members_recompute, the table's one writer of rows, recording its progress in the
// row 20261203101734 creates, strictly after both trigger migrations committed. Each batch
// recomputes its issues' own rows (no descendants), which leaves each issue's membership as the walk
// holds it and each row with its issue's values.
var PriorityMembersFill = CursorFill{
	name: "priority_members", table: "priority_members_fill", article: "a",
	gone:          ErrPriorityMembersProgressGone,
	recompute:     `select public.priority_members_recompute($1::text[], null, false)`,
	beganLine:     priorityMembersFillBeganLine,
	waitingLine:   priorityMembersFillWaitingLine,
	fillingLine:   priorityMembersFillFillingLine,
	finishedLine:  priorityMembersFillFinishedLine,
	nothingLine:   priorityMembersFillNothingLine,
	batchSize:     PriorityMembersBatch,
	progressEvery: cursorFillProgressEvery,
}

// PriorityMembersFieldsFill is the fill of the fields: it writes the seven issue values
// 20261206010100 stores on each row into the rows stored before the recompute wrote them and
// before 20261206010101's triggers kept them, updating each row of its issues in place where it
// holds other values, and inserting none, recording its progress in the row 20261206010102 creates.
// Its last batch, the one that finds no issue left and records the pass done, deletes every row
// whose issue is gone: the rows of an issue deleted before 20261206010101 created the trigger that
// deletes a deleted issue's rows, which hold null values the update never writes, since it writes
// rows from their issue. The read over the stored values counts priority_members with no join to
// issues (api/priority_queries.go, priorityReadQuery and prioritySummaryQuery), so once the pass is
// done it would count such a row under no status, where the walk counts nothing of an issue that is
// gone.
var PriorityMembersFieldsFill = CursorFill{
	name: "priority_members fields", table: "priority_members_fields_fill", article: "a",
	gone: ErrPriorityMembersFieldsProgressGone,
	recompute: `
		update priority_members m
		set project_key = i.project_key, status = i.status, closed_at = i.closed_at, claimed = i.claimed_by is not null,
		    last_seq = i.last_seq, last_event_at = i.last_event_at, last_event_at_seq = i.last_event_at_seq
		from issues i
		where m.issue_key = any($1::text[]) and i.key = m.issue_key
			and (m.project_key, m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq)
			    is distinct from (i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq, i.last_event_at, i.last_event_at_seq)`,
	last: `
		delete from priority_members m
		where not exists (select from issues i where i.key = m.issue_key)`,
	beganLine:     priorityMembersFieldsFillBeganLine,
	waitingLine:   priorityMembersFieldsFillWaitingLine,
	fillingLine:   priorityMembersFieldsFillFillingLine,
	finishedLine:  priorityMembersFieldsFillFinishedLine,
	nothingLine:   priorityMembersFieldsFillNothingLine,
	batchSize:     PriorityMembersBatch,
	progressEvery: cursorFillProgressEvery,
}

// PriorityMembersOrderFill is the fill of the order: it writes the rank and the creation time
// 20261206095642 stores on each row into the rows stored before the recompute wrote them and
// before 20261206095643's trigger kept the rank, updating each row of its issues in place where it
// holds other values, and inserting none, recording its progress in the row 20261206095644
// creates. It deletes nothing: a row of an issue that is gone is the fields fill's to delete
// (PriorityMembersFieldsFill), and a priority's page, which reads these two, reads them only once
// that fill is done too (api/priority_page.go, priorityPageSource).
var PriorityMembersOrderFill = CursorFill{
	name: "priority_members order", table: "priority_members_order_fill", article: "a",
	gone: ErrPriorityMembersOrderProgressGone,
	recompute: `
		update priority_members m
		set rank = i.rank, created_at = i.created_at
		from issues i
		where m.issue_key = any($1::text[]) and i.key = m.issue_key
			and (m.rank, m.created_at) is distinct from (i.rank, i.created_at)`,
	beganLine:     priorityMembersOrderFillBeganLine,
	waitingLine:   priorityMembersOrderFillWaitingLine,
	fillingLine:   priorityMembersOrderFillFillingLine,
	finishedLine:  priorityMembersOrderFillFinishedLine,
	nothingLine:   priorityMembersOrderFillNothingLine,
	batchSize:     PriorityMembersBatch,
	progressEvery: cursorFillProgressEvery,
}

// PriorityMembersChainFill is the fill of the chains: it writes the chain of projects
// 20261218171509 stores on each row into the rows stored before the recompute wrote it and before
// 20261218171510's trigger kept it, by recomputing each issue's own rows through
// priority_members_recompute, the table's one writer of rows, as PriorityMembersFill does, so each
// row takes its chain with the membership and the values it already holds, recording its progress
// in the row 20261218171511 creates. The priorities read walks until it records itself done
// (api/priority_queries.go, priorityMembersChainFilled), since a row it has not reached holds its
// chain null.
var PriorityMembersChainFill = CursorFill{
	name: "priority_members chain", table: "priority_members_chain_fill", article: "a",
	gone:          ErrPriorityMembersChainProgressGone,
	recompute:     `select public.priority_members_recompute($1::text[], null, false)`,
	beganLine:     priorityMembersChainFillBeganLine,
	waitingLine:   priorityMembersChainFillWaitingLine,
	fillingLine:   priorityMembersChainFillFillingLine,
	finishedLine:  priorityMembersChainFillFinishedLine,
	nothingLine:   priorityMembersChainFillNothingLine,
	batchSize:     PriorityMembersBatch,
	progressEvery: cursorFillProgressEvery,
}

// PriorityMembersFillDone answers whether the priority_members boot fill has recorded itself
// finished. It reads the table's one row and takes no lock.
func (s *Store) PriorityMembersFillDone(ctx context.Context) (bool, error) {
	return PriorityMembersFill.Done(ctx, s)
}

// PriorityMembersFieldsFillDone answers whether the boot fill of the fields priority_members
// stores (FillPriorityMembersFields) has recorded itself finished. It reads the table's one row
// and takes no lock.
func (s *Store) PriorityMembersFieldsFillDone(ctx context.Context) (bool, error) {
	return PriorityMembersFieldsFill.Done(ctx, s)
}

// PriorityMembersOrderFillDone answers whether the boot fill of the rank and the creation time
// priority_members stores (FillPriorityMembersOrder) has recorded itself finished. It reads the
// table's one row and takes no lock.
func (s *Store) PriorityMembersOrderFillDone(ctx context.Context) (bool, error) {
	return PriorityMembersOrderFill.Done(ctx, s)
}

// PriorityMembersChainFillDone answers whether the boot fill of the chains priority_members stores
// (FillPriorityMembersChain) has recorded itself finished. It reads the table's one row and takes
// no lock.
func (s *Store) PriorityMembersChainFillDone(ctx context.Context) (bool, error) {
	return PriorityMembersChainFill.Done(ctx, s)
}

// FillPriorityMembers populates priority_members for every issue stored before its triggers, and
// answers how many issues its own batches processed (CursorFill.Run says how it waits and
// batches).
func (s *Store) FillPriorityMembers(ctx context.Context) (int64, error) {
	return PriorityMembersFill.Run(ctx, s)
}

// FillPriorityMembersFields writes into priority_members the seven issue values 20261206010100
// stores on each row (the project, the status, the close, whether the issue is claimed, its
// last_seq and its newest-event pair) for every row stored before that migration's recompute wrote
// them and 20261206010101's triggers kept them, by updating every issue's rows in place where they
// hold other values than the issue's, and answers how many issues its own batches processed. It
// takes no lease, for FillPriorityMembers' reason, and records its place in
// priority_members_fields_fill (20261206010102), whose migration_xid it waits past before its
// first batch, as FillPriorityMembers waits past its own: a recompute that ran the function before
// 20261206010100, and an update of a value that fired no trigger, have then ended and their rows
// are visible to it (CursorFill.Run).
func (s *Store) FillPriorityMembersFields(ctx context.Context) (int64, error) {
	return PriorityMembersFieldsFill.Run(ctx, s)
}

// FillPriorityMembersOrder writes into priority_members the rank and the creation time
// 20261206095642 stores on each row for every row stored before that migration's recompute wrote
// them and 20261206095643's trigger kept the rank, by updating every issue's rows in place where
// they hold other values than the issue's, and answers how many issues its own batches processed.
// It takes no lease, for FillPriorityMembers' reason, and records its place in
// priority_members_order_fill (20261206095644), whose migration_xid it waits past before its first
// batch, as the other fills wait past theirs (CursorFill.Run).
func (s *Store) FillPriorityMembersOrder(ctx context.Context) (int64, error) {
	return PriorityMembersOrderFill.Run(ctx, s)
}

// FillPriorityMembersChain writes into priority_members the chain of projects 20261218171509
// stores on each row for every row stored before that migration's recompute wrote it and
// 20261218171510's trigger kept it, by recomputing each issue's own rows, and answers how many
// issues its own batches processed. It takes no lease, for FillPriorityMembers' reason, and
// records its place in priority_members_chain_fill (20261218171511), whose migration_xid it waits
// past before its first batch, as the other fills wait past theirs (CursorFill.Run).
func (s *Store) FillPriorityMembersChain(ctx context.Context) (int64, error) {
	return PriorityMembersChainFill.Run(ctx, s)
}
