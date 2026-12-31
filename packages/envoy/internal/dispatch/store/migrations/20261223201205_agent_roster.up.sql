-- Roster rows and their total must become visible with the answered source roster.
-- A silent answer must not replace the last roster.
create table public.agent_roster (
  session_id text primary key,
  last_seen bigint not null,
  state text not null,
  session jsonb not null
);
create index agent_roster_last_seen_session on public.agent_roster (last_seen desc, session_id collate "C");

create table public.agent_roster_state (
  singleton boolean primary key default true check (singleton),
  sent_at timestamptz not null,
  -- The listener bounds one roster's sessions below the API's integer limit.
  -- squawk-ignore prefer-bigint-over-int
  sessions integer not null
);

-- The source roster's row lock serializes writers, so unchanged sessions need no new row version.
create function public.agent_roster_keep(sessions jsonb, sent timestamptz) returns void language sql set work_mem = '64MB' as $$
  with listed as (
    select distinct on (coalesce(entry.value->>'session_id', ''))
           coalesce(entry.value->>'session_id', '') as session_id,
           coalesce((entry.value->>'last_seen')::bigint, 0) as last_seen,
           coalesce(nullif(entry.value->>'state', ''), 'live') as state,
           entry.value as session
      from jsonb_array_elements(case when jsonb_typeof($1) = 'array' then $1 else '[]'::jsonb end)
           with ordinality as entry (value, position)
     order by coalesce(entry.value->>'session_id', ''), entry.position desc
  ), changed as (
    select kept.session_id as kept_id, listed.session_id, listed.last_seen, listed.state, listed.session
      from public.agent_roster kept
           full join listed on listed.session_id = kept.session_id
     where (kept.last_seen, kept.state, kept.session) is distinct from (listed.last_seen, listed.state, listed.session)
  ), gone as (
    delete from public.agent_roster kept using changed
     where changed.session_id is null and kept.session_id = changed.kept_id
  ), joined as (
    insert into public.agent_roster as kept (session_id, last_seen, state, session)
    select session_id, last_seen, state, session from changed where session_id is not null
    on conflict (session_id) do update
       set last_seen = excluded.last_seen, state = excluded.state, session = excluded.session
     where (kept.last_seen, kept.state, kept.session) is distinct from (excluded.last_seen, excluded.state, excluded.session)
  )
  insert into public.agent_roster_state (singleton, sent_at, sessions)
  values (true, $2, (select count(*) from listed))
  on conflict (singleton) do update set sent_at = excluded.sent_at, sessions = excluded.sessions
$$;
revoke execute on function public.agent_roster_keep(jsonb, timestamptz) from public;

create function public.agent_roster_kept() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'agent_roster_kept requires READ COMMITTED isolation (got %)',
      pg_catalog.current_setting('transaction_isolation')
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  perform public.agent_roster_keep(new.sessions, new.sent_at);
  return null;
end;
$$;
revoke execute on function public.agent_roster_kept() from public;

create function public.agent_roster_cleared() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'agent_roster_cleared requires READ COMMITTED isolation (got %)',
      pg_catalog.current_setting('transaction_isolation')
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  delete from public.agent_roster;
  delete from public.agent_roster_state;
  return null;
end;
$$;
revoke execute on function public.agent_roster_cleared() from public;

-- Holding the source row prevents the fill from replacing a newer stored answer.
create function public.agent_roster_fill() returns integer language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
declare
  stored record;
begin
  select answered, sessions, sent_at into stored from public.route_roster for update;
  if not found then
    return 0;
  end if;
  if not stored.answered or exists (select 1 from public.agent_roster_state where sent_at >= stored.sent_at) then
    return 0;
  end if;
  perform public.agent_roster_keep(stored.sessions, stored.sent_at);
  return (select sessions from public.agent_roster_state);
end;
$$;
revoke execute on function public.agent_roster_fill() from public;

create trigger agent_roster_kept after insert or update of answered, sessions, sent_at on public.route_roster
  for each row when (new.answered) execute function public.agent_roster_kept();

create trigger agent_roster_cleared after delete on public.route_roster
  for each row execute function public.agent_roster_cleared();

create trigger agent_roster_truncated after truncate on public.route_roster
  for each statement execute function public.agent_roster_cleared();
