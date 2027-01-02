grant execute on function public.search_upkeep_artifact_versions_mark() to public;
grant execute on function public.search_upkeep_artifacts_mark() to public;
grant execute on function public.search_upkeep_count_rows() to public;
grant execute on function public.search_upkeep_embedding_rows() to public;
grant execute on function public.search_upkeep_issues_mark() to public;
grant execute on function public.search_upkeep_off() to public;
grant execute on function public.search_upkeep_preserve_truncated_markdown() to public;
grant execute on function public.search_upkeep_queue_truncate_refused() to public;
grant execute on function public.search_upkeep_truncated() to public;

delete from public.schema_migrations where version = 20261230094000;
