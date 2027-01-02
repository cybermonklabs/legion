-- The pairs in issue_sessions follow every event of an issue, including events that the writer whose commit runs the trigger cannot read.
-- Run as the caller, a recompute would take a later first_at, or delete a pair, from the events that row security leaves visible.
-- The release before this one runs the same functions as the tables' owner already, so its answers do not change. No row is read here.
alter function public.recompute_issue_session(text, text) security definer;
alter function public.recompute_issue_session(text, text) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.recompute_issue_session(text, text) from public;
alter function public.events_issue_sessions_inserted() security definer;
alter function public.events_issue_sessions_inserted() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_sessions_inserted() from public;
alter function public.events_issue_sessions_updated() security definer;
alter function public.events_issue_sessions_updated() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_sessions_updated() from public;
alter function public.events_issue_sessions_deleted() security definer;
alter function public.events_issue_sessions_deleted() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_sessions_deleted() from public;
alter function public.events_issue_sessions_truncated() security definer;
alter function public.events_issue_sessions_truncated() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_sessions_truncated() from public;
