-- Restricted writers must keep the same whole-source values as owner-connected builds.
create function public.kept_values_check_owner() returns void language plpgsql as $$
declare
  foreign_table pg_catalog.name;
begin
  select c.relname into foreign_table
    from pg_catalog.pg_class c
   where c.relnamespace = pg_catalog.pg_my_temp_schema()
     and c.relname in ('agent_activity_owed', 'user_agent_unread_owed', 'user_agent_unread_seeds', 'user_agent_unread_parents')
     and pg_catalog.pg_get_userbyid(c.relowner) <> current_user
   limit 1;
  if found then
    raise exception 'kept-value temporary table pg_temp.% belongs to another role', foreign_table
      using errcode = 'insufficient_privilege',
            hint = 'Open a new connection.';
  end if;
end;
$$;

create or replace function public.kept_values_owed_ready() returns void language plpgsql as $$
begin
  perform public.kept_values_check_owner();
  perform public.kept_values_begin();
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') = 'on' then
    return;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_owed', 'on', true);
end;
$$;

create or replace function public.kept_values_settle() returns trigger language plpgsql as $$
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') = 'on' then
    perform public.kept_values_check_owner();
  end if;
  perform public.kept_values_settle_now();
  return null;
end;
$$;

alter function public.agent_activity_asks_owed() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.agent_activity_asks_owed() from public;

alter function public.agent_activity_asks_truncated() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.agent_activity_asks_truncated() from public;

alter function public.agent_activity_events_owed() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.agent_activity_events_owed() from public;

alter function public.agent_activity_events_truncated() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.agent_activity_events_truncated() from public;

alter function public.agent_activity_issue_closed_owed() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.agent_activity_issue_closed_owed() from public;

alter function public.agent_roster_cleared() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.agent_roster_cleared() from public;

alter function public.agent_roster_kept() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.agent_roster_kept() from public;

alter function public.kept_values_settle() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.kept_values_settle() from public;

alter function public.user_agent_unread_messages_owed() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_agent_unread_messages_owed() from public;

alter function public.user_agent_unread_messages_truncated() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_agent_unread_messages_truncated() from public;

alter function public.user_agent_unread_read_owed() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_agent_unread_read_owed() from public;

alter function public.user_agent_unread_refresh_every_pair() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_agent_unread_refresh_every_pair() from public;

alter function public.user_agent_unread_reply_read_owed() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_agent_unread_reply_read_owed() from public;

alter function public.user_agent_unread_state_owed() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.user_agent_unread_state_owed() from public;

alter function public.agent_activity_refresh(text[]) set search_path = pg_catalog, public, pg_temp;
alter function public.agent_activity_fill_batch(integer) set search_path = pg_catalog, public, pg_temp;
alter function public.agent_activity_owe(text, boolean) set search_path = pg_catalog, public, pg_temp;
alter function public.agent_roster_fill() set search_path = pg_catalog, public, pg_temp;
alter function public.kept_values_begin() set search_path = pg_catalog, public, pg_temp;
alter function public.kept_values_owed_ready() set search_path = pg_catalog, public, pg_temp;
alter function public.kept_values_settle_now() set search_path = pg_catalog, public, pg_temp;
alter function public.kept_values_check_owner() set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_link(uuid, boolean) set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_root_of(uuid, boolean) set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_direct_pair(uuid) set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_refresh(text[], text[]) set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_owe(text, text) set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_owe_seed(uuid, text, boolean, boolean) set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_roots(boolean) set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_discovered() set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_guard() set search_path = pg_catalog, public, pg_temp;
alter function public.user_agent_unread_fill_batch(integer) set search_path = pg_catalog, public, pg_temp;

revoke all on function public.agent_open_asks(text) from public;
revoke all on function public.agent_last_activity(text) from public;
revoke all on function public.agent_activity_refresh(text[]) from public;
revoke all on function public.agent_activity_fill_batch(integer) from public;
revoke all on function public.agent_activity_owe(text, boolean) from public;
revoke all on function public.agent_roster_keep(jsonb, timestamptz) from public;
revoke all on function public.agent_roster_fill() from public;
revoke all on function public.kept_values_begin() from public;
revoke all on function public.kept_values_owed_ready() from public;
revoke all on function public.kept_values_settle_now() from public;
revoke all on function public.kept_values_check_owner() from public;
revoke all on function public.user_agent_unread_count(text, text) from public;
revoke all on function public.user_agent_unread_link(uuid, boolean) from public;
revoke all on function public.user_agent_unread_root_of(uuid, boolean) from public;
revoke all on function public.user_agent_unread_direct_pair(uuid) from public;
revoke all on function public.user_agent_unread_pair_of(uuid, text, text, jsonb) from public;
revoke all on function public.user_agent_unread_refresh(text[], text[]) from public;
revoke all on function public.user_agent_unread_owe(text, text) from public;
revoke all on function public.user_agent_unread_owe_seed(uuid, text, boolean, boolean) from public;
revoke all on function public.user_agent_unread_stripe(uuid) from public;
revoke all on function public.user_agent_unread_roots(boolean) from public;
revoke all on function public.user_agent_unread_discovered() from public;
revoke all on function public.user_agent_unread_guard() from public;
revoke all on function public.user_agent_unread_fill_batch(integer) from public;

do $bound_triggers$
declare
  foreign_trigger pg_catalog.text;
begin
  select pg_catalog.format('%I on %s', t.tgname, t.tgrelid::pg_catalog.regclass) into foreign_trigger
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_proc p on p.oid = t.tgfoid
   where p.oid = any(array[
     'public.agent_activity_asks_owed()'::pg_catalog.regprocedure,
     'public.agent_activity_asks_truncated()'::pg_catalog.regprocedure,
     'public.agent_activity_events_owed()'::pg_catalog.regprocedure,
     'public.agent_activity_events_truncated()'::pg_catalog.regprocedure,
     'public.agent_activity_issue_closed_owed()'::pg_catalog.regprocedure,
     'public.agent_roster_cleared()'::pg_catalog.regprocedure,
     'public.agent_roster_kept()'::pg_catalog.regprocedure,
     'public.kept_values_settle()'::pg_catalog.regprocedure,
     'public.user_agent_unread_messages_owed()'::pg_catalog.regprocedure,
     'public.user_agent_unread_messages_truncated()'::pg_catalog.regprocedure,
     'public.user_agent_unread_read_owed()'::pg_catalog.regprocedure,
     'public.user_agent_unread_refresh_every_pair()'::pg_catalog.regprocedure,
     'public.user_agent_unread_reply_read_owed()'::pg_catalog.regprocedure,
     'public.user_agent_unread_state_owed()'::pg_catalog.regprocedure
   ])
     and c.relowner <> p.proowner
   limit 1;
  if found then
    raise exception 'kept-value trigger % is bound to a table owned by another role', foreign_trigger
      using errcode = 'insufficient_privilege',
            hint = 'Remove the foreign-owned trigger before retrying the migration.';
  end if;
end;
$bound_triggers$;
