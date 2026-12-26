package store

import (
	"context"
)

// PriorityFillsDoneFunctionIdentity is the PostgreSQL regprocedure identity of the
// bounded completion-state helper for the four cursor-fill marker tables.
const PriorityFillsDoneFunctionIdentity = "public.dispatch_priority_fills_done()"

const priorityFillsDoneQuery = `select priority_members_done, priority_members_fields_done, priority_members_order_done, issue_resolved_done from public.dispatch_priority_fills_done()`

// PriorityFillStates holds only the completion flags of the four cursor-fill marker tables.
// A nil field means its marker row or marker table is absent.
type PriorityFillStates struct {
	PriorityMembers       *bool
	PriorityMembersFields *bool
	PriorityMembersOrder  *bool
	IssueResolved         *bool
}

// PriorityFillsDone reads only completion state for priority_members_fill,
// priority_members_fields_fill, priority_members_order_fill and issue_resolved_fill
// through the fixed bounded owner-run helper.
func (s *Store) PriorityFillsDone(ctx context.Context) (PriorityFillStates, error) {
	var state PriorityFillStates
	if err := s.Pool.QueryRow(ctx, priorityFillsDoneQuery).Scan(
		&state.PriorityMembers,
		&state.PriorityMembersFields,
		&state.PriorityMembersOrder,
		&state.IssueResolved,
	); err != nil {
		return PriorityFillStates{}, err
	}
	return state, nil
}

// PriorityFillsDoneSQL returns the migration SQL that installs the bounded completion helper
// with narrow execute privileges for dispatch_app alone.
func PriorityFillsDoneSQL() string {
	return `set local lock_timeout = '500ms';
create or replace function public.dispatch_priority_fills_done()
returns table (
  priority_members_done boolean,
  priority_members_fields_done boolean,
  priority_members_order_done boolean,
  issue_resolved_done boolean
)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if pg_catalog.to_regclass('public.priority_members_fill') is not null then
    select f.done into priority_members_done from public.priority_members_fill f;
  end if;
  if pg_catalog.to_regclass('public.priority_members_fields_fill') is not null then
    select f.done into priority_members_fields_done from public.priority_members_fields_fill f;
  end if;
  if pg_catalog.to_regclass('public.priority_members_order_fill') is not null then
    select f.done into priority_members_order_done from public.priority_members_order_fill f;
  end if;
  if pg_catalog.to_regclass('public.issue_resolved_fill') is not null then
    select f.done into issue_resolved_done from public.issue_resolved_fill f;
  end if;
  return next;
end
$$;
revoke all on function public.dispatch_priority_fills_done() from public, dispatch_row_limited;
grant execute on function public.dispatch_priority_fills_done() to dispatch_app;
do $reader_grant$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_priority_fills_done() from dispatch_reader;
  end if;
end
$reader_grant$;
`
}

// PriorityFillsDoneDownSQL returns the rollback SQL for PriorityFillsDoneSQL.
func PriorityFillsDoneDownSQL() string {
	return "drop function public.dispatch_priority_fills_done();\n"
}
