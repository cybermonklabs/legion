-- 20261217063010_issue_moves_rekey.up.sql — an issue moved to another project takes every row it
-- owns with it, the rows whose key only their key trigger holds included.
--
-- No route moves an issue, but the database admits an update of issues.project_key, and a row
-- keyed by the old project after a move is a row its new project's readers cannot see and its
-- old project's readers can: the misjudgment the stored keys exist to prevent. The tables whose
-- key a foreign key to issues (key, project_key) holds take the move by that key's `on update
-- cascade` (20261217062947 to 20261217063006). The tables whose key only their trigger holds
-- take it from this trigger, which re-keys them in the move's own statement:
--
-- - embedding_issue_sources, issue_sessions, issue_task_progress_rules (by issue_key) and
--   search_text_versions_spec (by id): project_key, the moved issue's new project;
-- - search_coverage_issues (by key): project_key, the moved issue's new project, on a row no
--   other transaction holds (`for update skip locked`). An embedding write holds its issue's row
--   until it commits (search_coverage_issue_refresh), and main holds an issue move to never wait
--   on one (store.TestMeaningVectorProjectMoveRepairsConcurrentCopy); a row this skips takes the
--   new project at its issue's next refresh that writes the row, since its key trigger fires on
--   every update (20261217063004), or at the coverage recount's next pass, which finds a row whose
--   key is not its issue's and re-keys it (embedqueue's staleIssueKeys and rekeyIssueStates). The
--   refresh that repairs the row runs inside a restricted request's own transaction, so it runs
--   as its owner from 20261218001200: under the policy flip slice 2 makes, a writer of another
--   project would find no row where the skipped one stands and its loop would never end. No
--   request reads the table: its readers are embedqueue's counts and coverage loops, and the
--   coverage route answers 404 to a caller who may not read every project before it reads a count
--   (api/search_coverage.go:36-58);
-- - check_result_retractions: project_key and target_project_key from the issues of its result,
--   where either is the moved issue;
-- - write_suggestions: project_key and target_project_key computed again, as their key trigger
--   computes them, for each suggestion whose source or target is the moved issue or an item of it
--   (its source issue, its source ask's issue, its suggested issue key, or the issue it suggests).
--
-- word_questions is keyed by its own project column and owns no issue, so a move leaves it as it
-- is. The trigger fires only where project_key changes (its WHEN), after the row is written, so
-- every read of issues inside it sees the moved issue in its new project. Its function runs as
-- its owner (security definer, search_path pinned) so it re-keys rows the writer's policy would
-- not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Each update writes key columns alone, which
-- no key trigger (`update of <parent column>`) and no audited trigger acts on.
--
-- This makes a function and a trigger. The trigger takes SHARE ROW EXCLUSIVE on issues, which
-- holds off writes of an issue and no read, for the catalog write alone, and reads no row. It
-- rewrites and refuses no row, and the release before moves no issue. Rollback is an image
-- rollback; the trigger stays.
create function public.dispatch_rekey_issue_children() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  update public.embedding_issue_sources set project_key = new.project_key where key = new.key;
  update public.search_coverage_issues s set project_key = new.project_key
  where s.key in (select c.key from public.search_coverage_issues c where c.key = new.key for update skip locked);
  update public.issue_sessions set project_key = new.project_key where issue_key = new.key;
  update public.issue_task_progress_rules set project_key = new.project_key where issue_key = new.key;
  update public.search_text_versions_spec set project_key = new.project_key where id = new.key;
  update public.check_result_retractions r set project_key = i.project_key, target_project_key = j.project_key
  from public.check_results c
  join public.issues i on i.key = c.issue_key
  join public.issues j on j.key = c.check_issue_key
  where r.result_id = c.id and new.key in (c.issue_key, c.check_issue_key);
  update public.write_suggestions s set
    project_key = public.dispatch_project_of_suggestion_source(
      s.source_issue_key, s.source_artifact_id, s.source_ask_id),
    target_project_key = public.dispatch_project_of_item(s.suggested_kind, s.suggested_id)
  where s.source_issue_key = new.key
    or s.suggested_issue_key = new.key
    or (s.suggested_kind = 'issue' and s.suggested_id = new.key)
    or s.source_ask_id in (select k.id from public.asks k where k.issue_key = new.key);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_issue_children() from public;
grant execute on function public.dispatch_rekey_issue_children() to dispatch_app;

create trigger issues_rekey_children after update of project_key on public.issues
	for each row when (old.project_key is distinct from new.project_key)
	execute function public.dispatch_rekey_issue_children();
