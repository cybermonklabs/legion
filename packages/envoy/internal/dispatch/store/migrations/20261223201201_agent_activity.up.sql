-- Session activity belongs to the session, independently of its presence in the listener's roster.
-- Source triggers cover older builds and direct SQL writers during rolling releases.
create table public.agent_activity (
  session_id text primary key,
  -- One session's open-ask count fits the API's integer representation.
  -- squawk-ignore prefer-bigint-over-int
  open_asks integer not null default 0,
  last_activity timestamptz
);

create table public.agent_activity_fill (
  singleton boolean primary key default true check (singleton),
  session_id text not null default ''
);
insert into public.agent_activity_fill default values;

create function public.agent_open_asks(of_session text) returns integer language sql stable as $$
  select count(*)::int
    from public.asks a
    left join public.issues i on i.key = a.issue_key
   where a.state = 'open'
     and a.author->>'kind' = 'session'
     and a.author->>'id' = $1
     and (i.key is null or i.closed_at is null)
$$;

create function public.agent_last_activity(of_session text) returns timestamptz language sql stable as $$
  select e.created_at
    from public.events e
   where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
   order by e.created_at desc
   limit 1
$$;

-- The count needs a fresh statement snapshot after acquiring the session row.
-- A concurrent insert or delete can make either lock attempt miss, so retry until the row is held.
create function public.agent_activity_refresh(sessions text[]) returns void language plpgsql as $$
declare
  counted text;
  asked integer;
  active timestamptz;
begin
  for counted in select distinct listed from unnest(sessions) listed where listed is not null order by 1 loop
    loop
      perform 1 from public.agent_activity where session_id = counted for update;
      exit when found;
      insert into public.agent_activity (session_id) values (counted) on conflict (session_id) do nothing;
      exit when found;
    end loop;
    select public.agent_open_asks(counted), public.agent_last_activity(counted) into asked, active;
    if asked = 0 and active is null then
      delete from public.agent_activity where session_id = counted;
    else
      update public.agent_activity set open_asks = asked, last_activity = active
       where session_id = counted and (open_asks, last_activity) is distinct from (asked, active);
    end if;
  end loop;
end;
$$;

create function public.agent_activity_fill_batch(size integer) returns integer language plpgsql as $$
declare
  passed text;
  batch text[];
begin
  select session_id into passed from public.agent_activity_fill for update;
  if not found then
    return 0;
  end if;
  select coalesce(array_agg(taken.session_id order by taken.session_id), '{}') into batch
    from (
      select listed.session_id
        from (
          (select distinct e.actor->>'id' as session_id
             from public.events e
            where e.actor->>'kind' = 'session' and e.actor->>'id' > passed
            order by 1
            limit size)
          union
          (select distinct a.author->>'id'
             from public.asks a
            where a.author->>'kind' = 'session' and a.author->>'id' > passed
            order by 1
            limit size)
          union
          (select activity.session_id
             from public.agent_activity activity
            where activity.session_id > passed
            order by activity.session_id
            limit size)
        ) listed
       order by listed.session_id
       limit size
    ) taken;
  if cardinality(batch) = 0 then
    delete from public.agent_activity_fill;
    return 0;
  end if;
  perform public.agent_activity_refresh(batch);
  update public.agent_activity_fill set session_id = batch[cardinality(batch)];
  return cardinality(batch);
end;
$$;

-- Duplicate debts must not update a row: a bulk write would build unprunable version chains.
-- Temporary rows and the local flag must roll back together at savepoints.
create function public.kept_values_owed_ready() returns void language plpgsql as $$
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

create function public.agent_activity_owe(of_session text, recount boolean) returns void language plpgsql as $$
begin
  if of_session is null then
    return;
  end if;
  perform public.kept_values_owed_ready();
  insert into pg_temp.agent_activity_owed (session_id, counted) values (of_session, recount)
    on conflict do nothing;
end;
$$;

-- Source statements must finish before derived-state locks are acquired.
-- The lock order is priority, unread stripes, hydration stripes, sorted activity/unread rows,
-- then hydration facts and sorted list marks. No source row may be locked under those guards.
-- The priority lock also enforces fresh statement snapshots before any derived value is read.
-- Hydration debt stays absent until its functions exist at later migration prefixes.
create function public.kept_values_settle_now() returns void language plpgsql volatile as $$
declare
  owed record;
  active timestamptz;
  guarded_logins text[] := '{}';
  guarded_sessions text[] := '{}';
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') <> 'on' then
    return;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_owed', '', true);
  perform public.priority_members_trigger_lock('kept_values_settle_now', false);
  perform 1 from pg_temp.user_agent_unread_seeds limit 1;
  if found then
    select g.found_logins, g.found_sessions into guarded_logins, guarded_sessions
      from public.user_agent_unread_guard() g;
  end if;
  if coalesce(pg_catalog.current_setting('dispatch.comment_hydration_owed', true), '') = 'on' then
    perform public.comment_hydration_guard();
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
  if coalesce(pg_catalog.current_setting('dispatch.comment_hydration_owed', true), '') = 'on' then
    perform public.comment_hydration_settle();
  end if;
end;
$$;

create function public.kept_values_settle() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end;
$$;
