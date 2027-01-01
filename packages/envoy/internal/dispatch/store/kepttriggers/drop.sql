-- The schema after the removal of the older search upkeep, for tests and replay. A server removes
-- the same objects by store.RetireSearchUpkeep, under its lock bounds. Each statement passes over
-- what is already gone, so the script also finishes a removal that a server began.
--
-- Keep the upkeep mark and truncate triggers, the keyword and block-index triggers, and
-- embeddings.pending_since. Keep server_process_search_upkeep too, beside the mark, slot and age
-- tables: the fleet gate still reads it. The four indexes go before the columns that they read, as
-- a server drops them. Each function that stamps a table's project key goes after its table, whose
-- triggers call it. The last statement ends the key fill of the tables that go, as a server does:
-- their steps would meet a missing table.
drop trigger if exists issues_embeddings_enqueue on public.issues;
drop trigger if exists artifact_versions_issue_embeddings_enqueue on public.artifact_versions;
drop trigger if exists search_coverage_issues_rows on public.issues;
drop trigger if exists search_coverage_issues_truncate on public.issues;
drop trigger if exists search_coverage_artifacts_rows on public.artifacts;
drop trigger if exists search_coverage_artifacts_truncate on public.artifacts;
drop trigger if exists search_coverage_artifact_versions_rows on public.artifact_versions;
drop trigger if exists search_coverage_artifact_versions_insert on public.artifact_versions;
drop trigger if exists search_coverage_artifact_versions_delete on public.artifact_versions;
drop trigger if exists search_coverage_artifact_versions_truncate on public.artifact_versions;
drop trigger if exists search_coverage_embeddings_insert on public.embeddings;
drop trigger if exists search_coverage_embeddings_update on public.embeddings;
drop trigger if exists search_coverage_embeddings_delete on public.embeddings;
drop trigger if exists search_coverage_embeddings_truncate on public.embeddings;
drop trigger if exists search_coverage_components_insert on public.components;
drop trigger if exists search_coverage_components_delete on public.components;
drop trigger if exists search_coverage_components_truncate on public.components;
drop trigger if exists search_coverage_check_results_insert on public.check_results;
drop trigger if exists search_coverage_check_results_delete on public.check_results;
drop trigger if exists search_coverage_check_results_truncate on public.check_results;
drop trigger if exists search_coverage_handoffs_insert on public.handoffs;
drop trigger if exists search_coverage_handoffs_delete on public.handoffs;
drop trigger if exists search_coverage_handoffs_truncate on public.handoffs;
drop trigger if exists search_coverage_issue_classes on public.search_coverage_issues;
drop trigger if exists server_processes_search_upkeep_off on public.server_processes;

drop function if exists public.embeddings_enqueue_issue();
drop function if exists public.embeddings_enqueue_issue_spec();
drop function if exists public.embeddings_enqueue(text, text, text);
drop function if exists public.embeddings_enqueue_window(text, text, text, text[]);
drop function if exists public.search_coverage_issues_refresh();
drop function if exists public.search_coverage_artifacts_refresh();
drop function if exists public.search_coverage_artifact_versions_refresh();
drop function if exists public.search_coverage_count_rows();
drop function if exists public.search_coverage_count_embeddings();
drop function if exists public.search_coverage_truncated();
drop function if exists public.search_coverage_issue_classes();
drop function if exists public.search_coverage_issue_refresh(text);
drop function if exists public.search_coverage_issue_inputs(text, timestamptz, text, xid);
drop function if exists public.search_upkeep_off();

drop table if exists public.search_coverage_counts;
drop table if exists public.search_coverage_deltas;
drop table if exists public.search_coverage_issues;
drop function if exists public.search_coverage_issues_row_security_stamp();

drop index if exists public.embeddings_pending;
drop index if exists public.embeddings_window_unembedded_since;
drop index if exists public.embeddings_window_embedded_since;
drop index if exists public.embeddings_dead_model;
alter table public.embeddings
  drop column if exists next_attempt_at,
  drop column if exists attempt_count,
  drop column if exists confirmed_failures,
  drop column if exists dead,
  drop column if exists dead_model;

drop table if exists public.embedding_issue_sources;
drop function if exists public.embedding_issue_sources_row_security_stamp();

insert into public.key_fills as fill (table_name, started_at, done_at, unsourced)
values ('search_coverage_issues', now(), now(), 0), ('embedding_issue_sources', now(), now(), 0)
on conflict (table_name) do update set started_at = coalesce(fill.started_at, now()),
  done_at = coalesce(fill.done_at, now()), next_block = 0, stale = 0, unsourced = 0;
