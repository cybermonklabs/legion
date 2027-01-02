-- 20270101203006_older_search_upkeep_gone.up.sql: the tables and the functions of the older search upkeep go, with the record
-- of enqueued texts.
--
-- The files before this one took its triggers off the five large tables, so nothing calls these functions any more but the
-- triggers that go here. A server that removes the same objects takes embedding_issue_sources last, so a database without
-- that table has lost them all, and this file drops search_upkeep_enqueues alone there. No build reads or writes that one.
-- The functions stand outside the block, where the list of SQL functions that write (sqlfunctions_generated.go) is read from.
--
-- The key fill of the two tables that stored a project ends with them. A release that still fills keys would stop at a
-- missing table without its row here. An existing row keeps its times.
set local lock_timeout = '1s';

do $$
begin
  if to_regclass('public.embedding_issue_sources') is null then
    return;
  end if;
  lock table public.check_results, public.handoffs, public.server_processes in access exclusive mode;
  drop trigger if exists search_coverage_check_results_insert on public.check_results;
  drop trigger if exists search_coverage_check_results_delete on public.check_results;
  drop trigger if exists search_coverage_check_results_truncate on public.check_results;
  drop trigger if exists search_coverage_handoffs_insert on public.handoffs;
  drop trigger if exists search_coverage_handoffs_delete on public.handoffs;
  drop trigger if exists search_coverage_handoffs_truncate on public.handoffs;
  drop trigger if exists server_processes_search_upkeep_off on public.server_processes;

  drop table if exists public.search_coverage_counts;
  drop table if exists public.search_coverage_deltas;
  drop table if exists public.search_coverage_issues;
  drop table if exists public.embedding_issue_sources;

  insert into public.key_fills as fill (table_name, started_at, done_at, unsourced)
  values ('search_coverage_issues', now(), now(), 0), ('embedding_issue_sources', now(), now(), 0)
  on conflict (table_name) do update set started_at = coalesce(fill.started_at, now()),
    done_at = coalesce(fill.done_at, now()), next_block = 0, stale = 0, unsourced = 0;
end
$$;

-- squawk-ignore ban-drop-function
drop function if exists public.embeddings_enqueue_issue();
-- squawk-ignore ban-drop-function
drop function if exists public.embeddings_enqueue_issue_spec();
-- squawk-ignore ban-drop-function
drop function if exists public.embeddings_enqueue(text, text, text);
-- squawk-ignore ban-drop-function
drop function if exists public.embeddings_enqueue_window(text, text, text, text[]);
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_issues_refresh();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_artifacts_refresh();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_artifact_versions_refresh();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_count_rows();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_count_embeddings();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_truncated();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_issue_classes();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_issue_refresh(text);
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_issue_inputs(text, timestamptz, text, xid);
-- squawk-ignore ban-drop-function
drop function if exists public.search_upkeep_off();
-- squawk-ignore ban-drop-function
drop function if exists public.search_coverage_issues_row_security_stamp();
-- squawk-ignore ban-drop-function
drop function if exists public.embedding_issue_sources_row_security_stamp();

-- squawk-ignore ban-drop-table
drop table if exists public.search_upkeep_enqueues;
