-- user_threads_message and user_agent_thread_dismissed_clear run as their owner again.
--
-- 20261229043145 and 20261229043146 replace both functions with the rights of their caller. A database that already holds
-- 20261229080236, or that began from the baseline, runs those two after the owner's rights were given, and loses them.
--
-- An older build runs beside this: it only reads what the triggers write.
alter function public.user_threads_message() security definer;
alter function public.user_threads_message() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_threads_message() from public;
alter function public.user_agent_thread_dismissed_clear() security definer;
alter function public.user_agent_thread_dismissed_clear() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_agent_thread_dismissed_clear() from public;
