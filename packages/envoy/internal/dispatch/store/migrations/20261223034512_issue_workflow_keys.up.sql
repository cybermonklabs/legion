-- Only issues receives triggers. The design journal follows a move by foreign key;
-- the lending snapshot follows it by trigger and keeps its row if either issue is deleted.
-- A lending pass deletes its old rows before inserting their replacements. Those deletes
-- can hold row locks when the new inserts ask for issue KEY SHARE. A move that already
-- holds the issue could wait on one of those deleted rows. Take a lock that conflicts with
-- the pass's ROW EXCLUSIVE before the move (or delete) can lock an issue row. A plain
-- ROW EXCLUSIVE would not stop this cycle. The zz trigger runs after issues_move_lock_order,
-- keeping its table order intact. Reads and passes for different repositories do not lock
-- each other here; an issue move or delete does wait for current pass writes to finish.
create function public.dispatch_lock_issue_workflow_keys() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  lock table public.design_gate_changes in row exclusive mode;
  lock table public.merge_window_stack_lending in share row exclusive mode;
  return null;
end $$;
revoke execute on function public.dispatch_lock_issue_workflow_keys() from public;
grant execute on function public.dispatch_lock_issue_workflow_keys() to dispatch_app;

create trigger issues_zz_workflow_keys_lock before update of project_key or delete on public.issues
	for each statement execute function public.dispatch_lock_issue_workflow_keys();

create function public.dispatch_rekey_issue_lending() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  project text;
begin
  if tg_op = 'UPDATE' then
    if old.project_key is not distinct from new.project_key then
      return null;
    end if;
    project := new.project_key;
  end if;
  -- On DELETE the project is null. Clear only the side that named this issue;
  -- the other side, pass timestamps and all other snapshot data stay unchanged.
  update public.merge_window_stack_lending t
  set project_key = case when t.lower_issue = old.key then project else t.project_key end,
      target_project_key = case when t.lender_issue = old.key then project else t.target_project_key end
  where (t.lower_issue = old.key and t.project_key is distinct from project)
     or (t.lender_issue = old.key and t.target_project_key is distinct from project);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_issue_lending() from public;
grant execute on function public.dispatch_rekey_issue_lending() to dispatch_app;

create trigger issues_rekey_lending after update of project_key or delete on public.issues
	for each row execute function public.dispatch_rekey_issue_lending();
