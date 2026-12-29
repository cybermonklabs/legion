-- Restricted writers must keep the same whole-source values as owner-connected builds.
-- Administrative sessions can supply temporary tables of their own; the owner must never run their triggers.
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
            hint = 'Open a new connection; an administrator should SET ROLE to the owner of Dispatch''s tables before its first write.';
  end if;
end;
$$;

create or replace function public.kept_values_begin() returns void language plpgsql as $$
begin
  perform public.kept_values_check_owner();
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_begun', true), '') = 'on' then
    return;
  end if;
  if pg_catalog.to_regclass('pg_temp.user_agent_unread_parents') is null then
    create temporary table agent_activity_owed (
      session_id text not null,
      counted boolean not null,
      primary key (session_id, counted)
    );
    create temporary table user_agent_unread_owed (
      login text not null,
      session_id text not null,
      primary key (login, session_id)
    );
    create temporary table user_agent_unread_seeds (
      seed uuid not null,
      reader text not null,
      exclusive_guard boolean not null,
      old_view boolean not null,
      primary key (seed, reader, exclusive_guard, old_view)
    );
    create temporary table user_agent_unread_parents (
      node uuid primary key,
      parent uuid,
      inserted boolean not null
    );
  elsif pg_catalog.pg_relation_size('pg_temp.agent_activity_owed')
        + pg_catalog.pg_relation_size('pg_temp.user_agent_unread_owed')
        + pg_catalog.pg_relation_size('pg_temp.user_agent_unread_seeds')
        + pg_catalog.pg_relation_size('pg_temp.user_agent_unread_parents') > 524288 then
    truncate pg_temp.agent_activity_owed, pg_temp.user_agent_unread_owed,
             pg_temp.user_agent_unread_seeds, pg_temp.user_agent_unread_parents;
  else
    delete from pg_temp.agent_activity_owed;
    delete from pg_temp.user_agent_unread_owed;
    delete from pg_temp.user_agent_unread_seeds;
    delete from pg_temp.user_agent_unread_parents;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_begun', 'on', true);
end;
$$;

create or replace function public.kept_values_owed_ready() returns void language plpgsql as $$
begin
  perform public.kept_values_begin();
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') = 'on' then
    return;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_owed', 'on', true);
end;
$$;

create or replace function public.kept_values_settle_now() returns void language plpgsql volatile
  set plan_cache_mode = force_generic_plan as $$
declare
  owed record;
  active timestamptz;
  guarded_logins text[] := '{}';
  guarded_sessions text[] := '{}';
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') <> 'on' then
    return;
  end if;
  perform public.kept_values_check_owner();
  perform pg_catalog.set_config('dispatch.kept_values_owed', '', true);
  perform public.priority_members_trigger_lock('kept_values_settle_now', false);
  perform 1 from pg_temp.user_agent_unread_seeds limit 1;
  if found then
    select g.found_logins, g.found_sessions into guarded_logins, guarded_sessions
      from public.user_agent_unread_guard() g;
  end if;
  for owed in
    with taken as (delete from pg_temp.agent_activity_owed returning session_id, counted)
    select session_id, bool_or(counted) as counted from taken group by session_id order by session_id
  loop
    if owed.counted then
      perform public.agent_activity_refresh(array[owed.session_id]);
      continue;
    end if;
    perform 1 from public.agent_activity where session_id = owed.session_id for update;
    if not found then
      perform public.agent_activity_refresh(array[owed.session_id]);
      continue;
    end if;
    active := public.agent_last_activity(owed.session_id);
    update public.agent_activity set last_activity = active
     where session_id = owed.session_id and (last_activity is null or last_activity < active);
  end loop;
  for owed in
    with taken as (delete from pg_temp.user_agent_unread_owed returning login, session_id)
    select taken.login, taken.session_id from taken
    union
    select discovered.login, discovered.session_id
      from unnest(guarded_logins, guarded_sessions) as discovered(login, session_id)
    order by 1, 2
  loop
    perform public.user_agent_unread_refresh(array[owed.login], array[owed.session_id]);
  end loop;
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
