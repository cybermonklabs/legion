-- Run it only once no process serves a build that calls embedding_windows_dequeue. None of the other functions had a
-- setting of its own before the up file.
drop function public.embedding_windows_dequeue(text, text, text[]);

alter function public.embedding_windows_enqueue(text, text, jsonb) security invoker reset search_path;
alter function public.search_upkeep_artifact_versions_mark() security invoker reset search_path;
alter function public.search_upkeep_artifacts_mark() security invoker reset search_path;
alter function public.search_upkeep_count_rows() security invoker reset search_path;
alter function public.search_upkeep_embedding_rows() security invoker reset search_path;
alter function public.search_upkeep_issues_mark() security invoker reset search_path;
alter function public.search_upkeep_off() security invoker reset search_path;
alter function public.search_upkeep_preserve_truncated_markdown() security invoker reset search_path;
alter function public.search_upkeep_queue_truncate_refused() security invoker reset search_path;
alter function public.search_upkeep_touch_slots(int[]) security invoker reset search_path;
alter function public.search_upkeep_truncated() security invoker reset search_path;

delete from public.schema_migrations where version = 20261230112931;
