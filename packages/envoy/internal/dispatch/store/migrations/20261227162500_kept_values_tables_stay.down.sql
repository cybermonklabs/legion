-- Stop every server and session on this database first: a session keeps the tables it has made, and
-- the functions below leave their emptying to a commit that does not empty those.
alter function public.kept_values_settle_now() reset plan_cache_mode;

create or replace function public.kept_values_owed_ready() returns void language plpgsql as $$
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') = 'on' then
    return;
  end if;
  if pg_catalog.to_regclass('pg_temp.agent_activity_owed') is null then
    create temporary table agent_activity_owed (
      session_id text not null,
      counted boolean not null,
      primary key (session_id, counted)
    ) on commit delete rows;
  end if;
  if pg_catalog.to_regclass('pg_temp.user_agent_unread_owed') is null then
    create temporary table user_agent_unread_owed (
      login text not null,
      session_id text not null,
      primary key (login, session_id)
    ) on commit delete rows;
  end if;
  if pg_catalog.to_regclass('pg_temp.user_agent_unread_seeds') is null then
    create temporary table user_agent_unread_seeds (
      seed uuid not null,
      reader text not null,
      exclusive_guard boolean not null,
      old_view boolean not null,
      primary key (seed, reader, exclusive_guard, old_view)
    ) on commit delete rows;
  end if;
  if pg_catalog.to_regclass('pg_temp.user_agent_unread_parents') is null then
    create temporary table user_agent_unread_parents (
      node uuid primary key,
      parent uuid,
      inserted boolean not null
    ) on commit delete rows;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_owed', 'on', true);
end;
$$;

create or replace function public.comment_hydration_tables_ready() returns void language plpgsql as $$
begin
  if pg_catalog.to_regclass('pg_temp.comment_hydration_due') is not null then
    return;
  end if;
  create temporary table comment_hydration_changed (
    identity text primary key, dependents boolean not null
  ) on commit delete rows;
  create temporary table comment_hydration_mark_seeds (
    operation text not null, item text not null, spec text not null, primary key (operation, item, spec)
  ) on commit delete rows;
  create temporary table comment_hydration_marks (
    owner_kind text not null, owner_key text not null, comment_id uuid not null,
    primary key (owner_kind, owner_key, comment_id)
  ) on commit delete rows;
  create temporary table comment_hydration_affected (id uuid primary key) on commit delete rows;
  create temporary table comment_hydration_identities (
    identity text primary key, exclusive_guard boolean not null
  ) on commit delete rows;
  create temporary table comment_hydration_due (
    singleton boolean primary key default true check (singleton)
  ) on commit delete rows;
  create constraint trigger comment_hydration_due after insert on pg_temp.comment_hydration_due
    deferrable initially deferred for each row execute function public.kept_values_settle();
  alter table pg_temp.comment_hydration_due enable always trigger comment_hydration_due;
end $$;

drop function public.kept_values_begin();
drop function public.kept_values_warm();
