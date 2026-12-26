package store

import (
	"context"
	"errors"
)

var ErrPriorityMembersProgressGone = errors.New("the priority_members fill has no progress row to read")

var ErrPriorityMembersFieldsProgressGone = errors.New("the priority_members fields fill has no progress row to read")

var ErrPriorityMembersOrderProgressGone = errors.New("the priority_members order fill has no progress row to read")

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
)

var PriorityMembersFill = CursorFill{
	name: "priority_members", table: "priority_members_fill", article: "a",
	gone:          ErrPriorityMembersProgressGone,
	doneField:     func(state PriorityFillStates) *bool { return state.PriorityMembers },
	recompute:     `select public.priority_members_recompute($1::text[], null, false)`,
	beganLine:     priorityMembersFillBeganLine,
	waitingLine:   priorityMembersFillWaitingLine,
	fillingLine:   priorityMembersFillFillingLine,
	finishedLine:  priorityMembersFillFinishedLine,
	nothingLine:   priorityMembersFillNothingLine,
	batchSize:     PriorityMembersBatch,
	progressEvery: cursorFillProgressEvery,
}

var PriorityMembersFieldsFill = CursorFill{
	name: "priority_members fields", table: "priority_members_fields_fill", article: "a",
	gone:      ErrPriorityMembersFieldsProgressGone,
	doneField: func(state PriorityFillStates) *bool { return state.PriorityMembersFields },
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

var PriorityMembersOrderFill = CursorFill{
	name: "priority_members order", table: "priority_members_order_fill", article: "a",
	gone:      ErrPriorityMembersOrderProgressGone,
	doneField: func(state PriorityFillStates) *bool { return state.PriorityMembersOrder },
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

func (s *Store) PriorityMembersFillDone(ctx context.Context) (bool, error) {
	return PriorityMembersFill.Done(ctx, s)
}

func (s *Store) PriorityMembersFieldsFillDone(ctx context.Context) (bool, error) {
	return PriorityMembersFieldsFill.Done(ctx, s)
}

func (s *Store) PriorityMembersOrderFillDone(ctx context.Context) (bool, error) {
	return PriorityMembersOrderFill.Done(ctx, s)
}

func (s *Store) FillPriorityMembers(ctx context.Context) (int64, error) {
	return PriorityMembersFill.Run(ctx, s)
}

func (s *Store) FillPriorityMembersFields(ctx context.Context) (int64, error) {
	return PriorityMembersFieldsFill.Run(ctx, s)
}

func (s *Store) FillPriorityMembersOrder(ctx context.Context) (int64, error) {
	return PriorityMembersOrderFill.Run(ctx, s)
}
