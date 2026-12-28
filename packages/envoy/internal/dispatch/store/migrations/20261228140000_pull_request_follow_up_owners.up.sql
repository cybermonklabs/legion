-- 20261228140000_pull_request_follow_up_owners.up.sql - seven triggers that write follow-up rows run as their owner.
--
-- Each of them writes rows of the pull request or the staging whose saved row fires it. With the caller's
-- rights such a row is left out where a policy hides it from the writer, and check_states_owe_former_head
-- calls a function that no request may run.
alter function public.check_states_owe_former_head() security definer;
alter function public.check_states_owe_former_head() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_former_head() from public;
alter function public.merge_bot_mark_notice_told() security definer;
alter function public.merge_bot_mark_notice_told() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.merge_bot_mark_notice_told() from public;
alter function public.pull_request_event_window_checks_cause() security definer;
alter function public.pull_request_event_window_checks_cause() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.pull_request_event_window_checks_cause() from public;
alter function public.pull_request_former_heads_close() security definer;
alter function public.pull_request_former_heads_close() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.pull_request_former_heads_close() from public;
alter function public.pull_request_heads_older_read() security definer;
alter function public.pull_request_heads_older_read() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.pull_request_heads_older_read() from public;
alter function public.pull_request_heads_unread_write() security definer;
alter function public.pull_request_heads_unread_write() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.pull_request_heads_unread_write() from public;
alter function public.pull_request_window_checks_cause() security definer;
alter function public.pull_request_window_checks_cause() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.pull_request_window_checks_cause() from public;
