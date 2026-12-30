-- PUBLIC can bind no trigger function of search upkeep any more, as 20261229060000 did for the trigger
-- functions that stood before it. They run with the writer's rights, and a trigger fires for a writer
-- that may not execute its function. Only the rights of functions change: that locks no table, and an
-- image rollback needs nothing.
revoke execute on function public.search_upkeep_artifact_versions_mark() from public;
revoke execute on function public.search_upkeep_artifacts_mark() from public;
revoke execute on function public.search_upkeep_count_rows() from public;
revoke execute on function public.search_upkeep_embedding_rows() from public;
revoke execute on function public.search_upkeep_issues_mark() from public;
revoke execute on function public.search_upkeep_off() from public;
revoke execute on function public.search_upkeep_preserve_truncated_markdown() from public;
revoke execute on function public.search_upkeep_queue_truncate_refused() from public;
revoke execute on function public.search_upkeep_truncated() from public;
