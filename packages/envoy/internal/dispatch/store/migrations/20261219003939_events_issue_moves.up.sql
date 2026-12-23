-- 20261219003939_events_issue_moves.up.sql — an issue moved to another project takes its events and
-- the rows keyed from them, and locks their tables before it locks any issue row.
--
-- issues_move_lock_order_events takes ROW EXCLUSIVE on each table of this slice whose key trigger
-- reads an issue `for key share`, before the move's statement locks any issue row, as
-- issues_move_lock_order (20261217063012) does and for its reason: a writer takes the table and then
-- the issue row, so a move that took the issue row first and then waited on a table held by a writer
-- waiting on that row would deadlock. ROW EXCLUSIVE conflicts with no ordinary insert or update.
--
-- Child events depend on the named child's project even when another issue owns the event.
-- Use the partial index for those rows. A move of the outer issue does not write events of
-- an existing child: it cannot overwrite the key written by a concurrent move of that child.
--
-- issues_rekey_events leaves out the events of the issue's documents, which the document's move
-- re-keys (20261219003940), event_write_ids, which takes the move by its foreign key's `on update
-- cascade` (20261219003935), and project_access_changes, a project's rows, which no issue's move
-- changes.
--
-- Both functions run as their owner (security definer, search_path pinned), so they lock and
-- re-key rows the writer's policy would not show, and revoke EXECUTE from PUBLIC and grant it to
-- dispatch_app (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin).
--
-- This makes two functions and two triggers. Making a trigger takes SHARE ROW EXCLUSIVE on issues
-- for its catalog write and reads no row. It rewrites and refuses no row, and the release before
-- moves no issue. Rollback is an image rollback; the triggers stay.
create function public.dispatch_events_move_lock_order() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  lock table
    public.event_write_ids,
    public.events,
    public.outbox_role_copy_expiries,
    public.outbox_role_undelivered_notes,
    public.project_access_changes
  in row exclusive mode;
  return null;
end $$;
revoke execute on function public.dispatch_events_move_lock_order() from public;
grant execute on function public.dispatch_events_move_lock_order() to dispatch_app;

create trigger issues_move_lock_order_events before update of project_key on public.issues
	for each statement execute function public.dispatch_events_move_lock_order();

create function public.dispatch_rekey_issue_events() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  with keyed as materialized (
    select e.id, s.subject_project
    from public.events e
    cross join lateral public.dispatch_subject_of_event(new.project_key, e.issue_key, e.artifact_id, e.type,
      case when e.type in ('child.added', 'child.status', 'child.removed') then e.payload end) s
    where e.issue_key = new.key
      and not exists (select 1 from public.issues child
        where child.key = public.dispatch_child_issue_of_event(e.type, e.payload))
    union all
    select e.id, new.project_key
    from public.events e
    where public.dispatch_child_issue_of_event(e.type, e.payload) = new.key
  ), changed as (
    update public.events e set subject_project = k.subject_project
    from keyed k where e.id = k.id and e.subject_project is distinct from k.subject_project
    returning e.id, e.subject_project
  )
  update public.outbox_role_copy_expiries x set project_key = e.subject_project
  from changed e where x.event_id = e.id;
  update public.outbox_role_undelivered_notes set project_key = new.project_key where issue_key = new.key;
  return null;
end $$;
revoke execute on function public.dispatch_rekey_issue_events() from public;
grant execute on function public.dispatch_rekey_issue_events() to dispatch_app;

create trigger issues_rekey_events after update of project_key on public.issues
	for each row when (old.project_key is distinct from new.project_key)
	execute function public.dispatch_rekey_issue_events();
