-- 20261218184406_events_issue_moves.up.sql — an issue moved to another project takes its events and
-- the rows keyed from them, and locks their tables before it locks any issue row.
--
-- 20261217063010 and 20261217063012 do both for slice 2k's tables; these triggers stand beside
-- theirs on issues rather than replacing their functions, so two key slices open at once never
-- replace one function each with a body the other lacks.
--
-- issues_move_lock_order_events takes ROW EXCLUSIVE on each table of this slice whose key trigger
-- reads an issue `for key share` (events, event_write_ids, outbox_role_copy_expiries,
-- outbox_role_undelivered_notes, project_access_changes), before the move's statement locks any
-- issue row, as issues_move_lock_order does and for its reason: a writer takes the table and then
-- the issue row, so a move that took the issue row first and then waited on a table held by a writer
-- waiting on that row would deadlock. ROW EXCLUSIVE conflicts with no ordinary insert or update.
--
-- issues_rekey_events re-keys, in the move's own statement, what the move takes to the new project:
-- the issue's events (subject_project; an issue's event has no owner), the copy expiries of those
-- events and the undelivered notes posted on the issue (project_key). event_write_ids takes the move
-- by its foreign key's `on update cascade` (20261218184402), and project_access_changes are a
-- project's, which no issue's move changes. It fires only where project_key changes (its WHEN),
-- after the row is written. Each update writes key columns alone, which no trigger on those tables
-- acts on.
--
-- Both functions run as their owner (security definer, search_path pinned), so they lock and
-- re-key rows the writer's policy would not show, and revoke EXECUTE from PUBLIC and grant it to
-- dispatch_app (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin).
--
-- This makes two functions and two triggers. Making a trigger takes SHARE ROW EXCLUSIVE on issues
-- for its catalog write and reads no row. It rewrites and refuses no row, and the release before
-- moves no issue. Rollback is an image rollback; the triggers stay.
create function public.dispatch_events_move_lock_order() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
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
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  update public.events set subject_project = new.project_key where issue_key = new.key;
  update public.outbox_role_copy_expiries x set project_key = new.project_key
  where x.event_id in (select e.id from public.events e where e.issue_key = new.key);
  update public.outbox_role_undelivered_notes set project_key = new.project_key where issue_key = new.key;
  return null;
end $$;
revoke execute on function public.dispatch_rekey_issue_events() from public;
grant execute on function public.dispatch_rekey_issue_events() to dispatch_app;

create trigger issues_rekey_events after update of project_key on public.issues
	for each row when (old.project_key is distinct from new.project_key)
	execute function public.dispatch_rekey_issue_events();
