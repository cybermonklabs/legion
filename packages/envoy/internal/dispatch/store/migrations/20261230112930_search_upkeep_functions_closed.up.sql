-- 20261230112930_search_upkeep_functions_closed.up.sql: PUBLIC can neither call nor bind a function that keeps what
-- search has to do after a write.
--
-- It is a migration of its own because it has to be committed before the next one,
-- 20261230112931_search_upkeep_function_owners, looks for bindings: a role that may execute a trigger function can bind
-- it to a table of its own, and that trigger stays when the function is turned over to its owner.
--
-- dispatch_app gets the three functions that a request calls itself when it writes the windows of a text
-- (queueWindowsBounded in refs), and the two that the report of search coverage calls (Coverage in embedqueue). Those two
-- keep their caller's rights, so search_upkeep_issue_classes answers a request the keys of the issues that its viewer
-- sees, and no others. No other function needs a right for it: a trigger fires for a writer that may not execute its
-- function, and what a function that runs as its owner calls, it calls with the owner's rights.
--
-- Only the rights of functions change. That locks no table. A server of the release before calls these functions as their
-- owner, so it serves beside this file, and an image rollback needs nothing.

revoke execute on function public.embedding_windows_enqueue(text, text, jsonb) from public;
revoke execute on function public.search_upkeep_artifact_versions_mark() from public;
revoke execute on function public.search_upkeep_artifacts_mark() from public;
revoke execute on function public.search_upkeep_count_rows() from public;
revoke execute on function public.search_upkeep_embedding_rows() from public;
revoke execute on function public.search_upkeep_emit_count(text, bigint) from public;
revoke execute on function public.search_upkeep_emit_issue_text(text[]) from public;
revoke execute on function public.search_upkeep_issue_classes(text[]) from public;
revoke execute on function public.search_upkeep_issues_mark() from public;
revoke execute on function public.search_upkeep_kept_triggers_stand() from public;
revoke execute on function public.search_upkeep_off() from public;
revoke execute on function public.search_upkeep_preserve_truncated_markdown() from public;
revoke execute on function public.search_upkeep_queue_truncate_refused() from public;
revoke execute on function public.search_upkeep_slot(text, text) from public;
revoke execute on function public.search_upkeep_touch_issues(text[]) from public;
revoke execute on function public.search_upkeep_touch_slots(int[]) from public;
revoke execute on function public.search_upkeep_truncated() from public;

grant execute on function public.embedding_windows_enqueue(text, text, jsonb) to dispatch_app;
grant execute on function public.search_upkeep_issue_classes(text[]) to dispatch_app;
grant execute on function public.search_upkeep_kept_triggers_stand() to dispatch_app;
grant execute on function public.search_upkeep_slot(text, text) to dispatch_app;
grant execute on function public.search_upkeep_touch_slots(int[]) to dispatch_app;
