-- Session activity belongs to the session, independently of its presence in the listener's roster.
-- Source triggers cover older builds and direct SQL writers during rolling releases.
--
-- The trigger functions of this family run as their owner. With the writer's rights they would count only
-- the rows that a row policy shows the writer, and store that count for everybody. What they call then
-- runs with their rights too. PUBLIC may execute none of them, because a role that may execute an
-- owner-run trigger function can bind it to a table of its own and have its own code run by it.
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
revoke execute on function public.agent_open_asks(text) from public;

create function public.agent_last_activity(of_session text) returns timestamptz language sql stable as $$
  select e.created_at
    from public.events e
   where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
   order by e.created_at desc
   limit 1
$$;
revoke execute on function public.agent_last_activity(text) from public;

-- The count needs a fresh statement snapshot after acquiring the session row.
-- A concurrent insert or delete can make either lock attempt miss, so retry until the row is held.
create function public.agent_activity_refresh(sessions text[]) returns void language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.agent_activity_refresh(text[]) from public;

-- A distinct over events would read every event of each session to list it, so the walk takes one index
-- probe for each. It answers the ids in their order, and an order by would run it to the last session.
create function public.agent_activity_fill_batch(size integer) returns integer language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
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
          (with recursive walk (session_id) as (
             (select e.actor->>'id'
                from public.events e
               where e.actor->>'kind' = 'session' and e.actor->>'id' > passed
               order by e.actor->>'id'
               limit 1)
             union all
             select (select e.actor->>'id'
                       from public.events e
                      where e.actor->>'kind' = 'session' and e.actor->>'id' > walk.session_id
                      order by e.actor->>'id'
                      limit 1)
               from walk
              where walk.session_id is not null
           )
           select walk.session_id from walk where walk.session_id is not null limit size)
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
revoke execute on function public.agent_activity_fill_batch(integer) from public;

-- Four temporary tables hold what a transaction owes the kept values, and no commit empties them. One
-- that did would rebuild their indexes inside the lock that every write of one issue waits for, and
-- each rebuild discards the session's plans of the statements that read them. So each transaction
-- empties the tables itself, before its first use.
--
-- Not at a settlement: user_agent_unread_parents holds the chain that other transactions see until
-- this one commits, and a transaction can settle more than once. A flag of the transaction, apart
-- from the one a settlement clears, tells the first use. It rolls back with the savepoint that set
-- it, as the emptying does.
--
-- Nothing vacuums a temporary table, so each deleted row leaves its line pointer behind and every
-- later scan passes it. Past half a megabyte the tables are truncated instead. For the same reason a
-- debt that a transaction already holds is inserted once and never updated.
--
-- Deleting a row, or making a table, gives the transaction its id, and no write may hold one while it
-- waits for its owner's lock: the readers of events wait for the oldest id. So a write reaches
-- kept_values_begin only through the triggers, after its lock.
create function public.kept_values_begin() returns void language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
begin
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
revoke execute on function public.kept_values_begin() from public;

-- The debt tables stay with the connection and belong to the role that made them. A table of another
-- role can carry that role's triggers, and a statement of these functions would run them as the owner.
create function public.kept_values_check_owner() returns void language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.kept_values_check_owner() from public;

create function public.kept_values_owed_ready() returns void language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.kept_values_check_owner();
  perform public.kept_values_begin();
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') = 'on' then
    return;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_owed', 'on', true);
end;
$$;
revoke execute on function public.kept_values_owed_ready() from public;

create function public.agent_activity_owe(of_session text, recount boolean) returns void language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if of_session is null then
    return;
  end if;
  perform public.kept_values_owed_ready();
  insert into pg_temp.agent_activity_owed (session_id, counted) values (of_session, recount)
    on conflict do nothing;
end;
$$;
revoke execute on function public.agent_activity_owe(text, boolean) from public;

-- Source statements must finish before derived-state locks are acquired.
-- The lock order is priority, unread stripes, then sorted activity and unread rows. No source row may
-- be locked under those guards.
-- The priority lock also enforces fresh statement snapshots before any derived value is read.
-- The planner expects ten ids of an array it cannot see, so it prefers a new plan for each short
-- one, and planning is most of what the settlement of one write costs.
create function public.kept_values_settle_now() returns void language plpgsql volatile
  set plan_cache_mode = force_generic_plan set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.kept_values_settle_now() from public;

create function public.kept_values_settle() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') = 'on' then
    perform public.kept_values_check_owner();
  end if;
  perform public.kept_values_settle_now();
  return null;
end;
$$;
revoke execute on function public.kept_values_settle() from public;
