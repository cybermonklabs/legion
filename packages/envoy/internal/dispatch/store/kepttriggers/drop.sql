-- The contract step's schema for tests and replay. Keep the upkeep mark and truncate
-- triggers, the keyword and block-index triggers, and embeddings.pending_since. Keep
-- server_process_search_upkeep too, beside the mark, slot and age tables: the fleet gate still
-- reads it, to stay on and log when a process of the release before registers. Its trigger,
-- server_processes_search_upkeep_off, goes. embeddings_dead_model (migration
-- 20261204071105) goes before the columns: it keys embeddings.dead_model and tests
-- embeddings.dead, which the release before alone writes, and the dead arm of the coverage
-- pass reads embedding_queue_dead_model instead.
-- A database can still owe the two window indexes and embeddings_dead_model, so their drops say
-- if exists, and the release that takes this step on a server also retires the three
-- (retiredIndexes in retired_indexes.go): the background job would otherwise go on building them.
drop trigger issues_embeddings_enqueue on public.issues;
drop trigger artifact_versions_issue_embeddings_enqueue on public.artifact_versions;
drop trigger search_coverage_issues_rows on public.issues;
drop trigger search_coverage_issues_truncate on public.issues;
drop trigger search_coverage_artifacts_rows on public.artifacts;
drop trigger search_coverage_artifacts_truncate on public.artifacts;
drop trigger search_coverage_artifact_versions_rows on public.artifact_versions;
drop trigger search_coverage_artifact_versions_insert on public.artifact_versions;
drop trigger search_coverage_artifact_versions_delete on public.artifact_versions;
drop trigger search_coverage_artifact_versions_truncate on public.artifact_versions;
drop trigger search_coverage_embeddings_insert on public.embeddings;
drop trigger search_coverage_embeddings_update on public.embeddings;
drop trigger search_coverage_embeddings_delete on public.embeddings;
drop trigger search_coverage_embeddings_truncate on public.embeddings;
drop trigger search_coverage_components_insert on public.components;
drop trigger search_coverage_components_delete on public.components;
drop trigger search_coverage_components_truncate on public.components;
drop trigger search_coverage_check_results_insert on public.check_results;
drop trigger search_coverage_check_results_delete on public.check_results;
drop trigger search_coverage_check_results_truncate on public.check_results;
drop trigger search_coverage_handoffs_insert on public.handoffs;
drop trigger search_coverage_handoffs_delete on public.handoffs;
drop trigger search_coverage_handoffs_truncate on public.handoffs;
drop trigger search_coverage_issue_classes on public.search_coverage_issues;
drop trigger server_processes_search_upkeep_off on public.server_processes;

drop function public.embeddings_enqueue_issue();
drop function public.embeddings_enqueue_issue_spec();
drop function public.embeddings_enqueue(text, text, text);
drop function public.embeddings_enqueue_window(text, text, text, text[]);
drop function public.search_coverage_issues_refresh();
drop function public.search_coverage_artifacts_refresh();
drop function public.search_coverage_artifact_versions_refresh();
drop function public.search_coverage_count_rows();
drop function public.search_coverage_count_embeddings();
drop function public.search_coverage_truncated();
drop function public.search_coverage_issue_classes();
drop function public.search_coverage_issue_refresh(text);
drop function public.search_coverage_issue_inputs(text, timestamptz, text, xid);
drop function public.search_upkeep_off();

drop table public.search_coverage_counts;
drop table public.search_coverage_deltas;
drop table public.search_coverage_issues;
-- The stamp of that table's project key, whose triggers go with it.
drop function public.search_coverage_issues_row_security_stamp();

drop index if exists public.embeddings_pending;
drop index if exists public.embeddings_window_unembedded_since;
drop index if exists public.embeddings_window_embedded_since;
drop index if exists public.embeddings_dead_model;
alter table public.embeddings
  drop column next_attempt_at,
  drop column attempt_count,
  drop column confirmed_failures,
  drop column dead,
  drop column dead_model;
