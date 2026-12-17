-- 20261217063012_issue_moves_lock_order.up.sql — a move of an issue to another project takes the
-- locks of the tables it re-keys before it takes any issue row's lock.
--
-- Each key trigger reads its issue `for key share` (20261217062945), so a writer of a keyed table
-- takes that table's ROW EXCLUSIVE lock and then an issue row's KEY SHARE. A move takes the issue
-- row's FOR UPDATE lock (it writes project_key, a column of the unique index issues (key,
-- project_key)) and then, through issues_rekey_children (20261217063010), the ROW EXCLUSIVE lock of
-- each table it re-keys: the opposite order. A writer that holds a table lock conflicting with ROW
-- EXCLUSIVE while its insert waits for the issue row closes the cycle. The release before this one
-- holds one such lock: the issue_sessions fill takes EXCLUSIVE on issue_sessions and then inserts a
-- batch (store/issue_sessions_fill.go:193-198), whose rows this release's key trigger keys. So the
-- deadlock is between two releases of a roll, and the fix is here rather than in Go: the old binary
-- needs no change.
--
-- This statement trigger fires before the update's scan, so the move takes these tables' ROW
-- EXCLUSIVE locks before it locks any issue row, in one fixed order, which is the order every
-- writer of one table takes. ROW EXCLUSIVE does not conflict with itself, so an ordinary insert
-- into any of them waits for nothing here; it conflicts with the fill's EXCLUSIVE, so a move that
-- meets a running fill waits at the table before it holds an issue row, and the fill's own inserts
-- go on to commit.
--
-- The tables are those whose key trigger locks an issue: every issue-keyed table of slice 2k but
-- search_coverage_issues, which keeps an unlocked key trigger because its rows are written inside
-- the embedding writer's transaction and a move must not wait on that writer
-- (store.TestMeaningVectorProjectMoveRepairsConcurrentCopy, 20261217063004). Its rows are re-keyed
-- `skip locked` and repaired by the coverage recount instead, so this trigger leaves it out and the
-- move still never waits on an embedding write. word_questions keys by its own project column and
-- holds no issue, and issue_component_members and priority_members have no key trigger.
--
-- A later key slice that gives another table a locking key trigger adds it here, in the function's
-- fixed order.
--
-- This makes a function and a trigger. Making the trigger takes SHARE ROW EXCLUSIVE on issues for
-- its catalog write and reads no row. It rewrites and refuses no row, and the release before moves
-- no issue, so it fires for no statement of that release. Rollback is an image rollback; the
-- trigger stays.
create function public.dispatch_issue_move_lock_order() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  lock table
    public.check_result_retractions,
    public.check_results,
    public.check_state_serials,
    public.check_state_sets,
    public.check_states,
    public.design_gates,
    public.embedding_issue_sources,
    public.handoffs,
    public.issue_components,
    public.issue_external_links,
    public.issue_links,
    public.issue_resolved,
    public.issue_role_holders,
    public.issue_role_session_holders,
    public.issue_sessions,
    public.issue_task_progress_rules,
    public.search_text_versions_spec,
    public.user_issue_state,
    public.write_suggestions
  in row exclusive mode;
  return null;
end $$;
revoke execute on function public.dispatch_issue_move_lock_order() from public;
grant execute on function public.dispatch_issue_move_lock_order() to dispatch_app;

create trigger issues_move_lock_order before update of project_key on public.issues
	for each statement execute function public.dispatch_issue_move_lock_order();
