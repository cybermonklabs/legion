-- 20261228160000_agent_activity_owner_rights.up.sql - the triggers that keep agent_activity,
-- user_agent_unread and issue_last_event run as their owner.
--
-- With the writer's rights, a session's count takes an open ask on a closed issue the writer cannot
-- see for one that has no issue, and counts it. These triggers also keep temporary tables for each
-- connection, which only the role that made them may use, and a request's connection changes its
-- role. What a trigger function calls runs with its rights.
alter function public.kept_values_settle() security definer;
alter function public.kept_values_settle() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.kept_values_settle() from public;
alter function public.agent_activity_events_owed() security definer;
alter function public.agent_activity_events_owed() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.agent_activity_events_owed() from public;
alter function public.agent_activity_events_truncated() security definer;
alter function public.agent_activity_events_truncated() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.agent_activity_events_truncated() from public;
alter function public.agent_activity_asks_owed() security definer;
alter function public.agent_activity_asks_owed() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.agent_activity_asks_owed() from public;
alter function public.agent_activity_asks_truncated() security definer;
alter function public.agent_activity_asks_truncated() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.agent_activity_asks_truncated() from public;
alter function public.agent_activity_issue_closed_owed() security definer;
alter function public.agent_activity_issue_closed_owed() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.agent_activity_issue_closed_owed() from public;
alter function public.user_agent_unread_refresh_every_pair() security definer;
alter function public.user_agent_unread_refresh_every_pair() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.user_agent_unread_refresh_every_pair() from public;
alter function public.user_agent_unread_messages_owed() security definer;
alter function public.user_agent_unread_messages_owed() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.user_agent_unread_messages_owed() from public;
alter function public.user_agent_unread_messages_truncated() security definer;
alter function public.user_agent_unread_messages_truncated() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.user_agent_unread_messages_truncated() from public;
alter function public.user_agent_unread_read_owed() security definer;
alter function public.user_agent_unread_read_owed() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.user_agent_unread_read_owed() from public;
alter function public.user_agent_unread_state_owed() security definer;
alter function public.user_agent_unread_state_owed() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.user_agent_unread_state_owed() from public;
alter function public.user_agent_unread_reply_read_owed() security definer;
alter function public.user_agent_unread_reply_read_owed() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.user_agent_unread_reply_read_owed() from public;
alter function public.events_issue_last_event_insert() security definer;
alter function public.events_issue_last_event_insert() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.events_issue_last_event_insert() from public;
alter function public.events_issue_last_event_truncate() security definer;
alter function public.events_issue_last_event_truncate() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.events_issue_last_event_truncate() from public;
alter function public.events_issue_last_event_delete() security definer;
alter function public.events_issue_last_event_delete() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.events_issue_last_event_delete() from public;
