-- 20261225070005_agent_roster.up.sql
--
-- The stored roster's sessions as rows (dispatch://INFRA-7293): agent_roster holds one row for
-- each session of the newest answered roster route_roster (0159) stored, its id, last_seen, state
-- and the session as the listener answered it, so GET /api/v2/agents reads one page of them in
-- one statement through agent_roster_last_seen_session, in the agents list's order (the newest
-- heartbeat first, then the session id byte for byte), where it read every session of the roster
-- and cut the page in Go. agent_roster_state's one row is the sent_at of the roster agent_roster
-- holds and the number of its sessions, which the page reads in the same statement, so a page is
-- never answered from a roster older than the one its request accepted and its total is read from
-- one row, where a count over agent_roster reads its heap (internal/dispatch/api/v2_misc.go,
-- listAgentsV2).
--
-- A trigger on route_roster keeps both, for every writer of the row: storeRouteRoster of this
-- build and of the release before it, which stores a newer sent_at only, so the trigger follows
-- the newest answer, and the tests and fixtures that store it with a bare statement. An answer
-- makes agent_roster equal to its sessions in one statement (agent_roster_keep): it joins the
-- answer to agent_roster once and writes only the rows that differ, inserting the sessions that
-- joined, deleting the ones that left and updating the ones whose last_seen, state or session
-- changed, so a store of an unchanged answer locks and logs no row of agent_roster, and a store
-- every 5 s changes a few hundred rows of a fleet of thousands (a heartbeat moves each session's
-- last_seen every 90 s), not every row. The function sets work_mem to 64MB while it runs: at
-- 22,890 sessions its sort, the answer it holds for its readers and the hash of its join take
-- about 7 MB each, which the default 4MB spills to disk (a store of an unchanged answer took 115
-- ms there, measured, and 70 ms at 64MB). A silence or a refill stores no sessions and leaves
-- both tables as they were: the agents list answers 503 then. A delete or a truncate of the
-- roster row empties both, as no roster is then stored. The trigger runs in the roster's own
-- store, so a reader sees the stored answer and its rows together, and a store the database
-- refuses keeps neither.
--
-- The agent-projection-fill release pass (store.FillAgentProjection), which envoy-dispatch
-- migrate or a step-off boot runs, copies the row stored before this migration, by
-- agent_roster_fill, below.
--
-- Both tables are new and declare no foreign key; the release before neither reads nor writes
-- them.
create table agent_roster (
  session_id text primary key,
  last_seen bigint not null,
  state text not null,
  session jsonb not null
);
create index agent_roster_last_seen_session on agent_roster (last_seen desc, session_id collate "C");

create table agent_roster_state (
  singleton boolean primary key default true check (singleton),
  sent_at timestamptz not null,
  -- sessions stays integer: it counts one roster's sessions, which the listener's stream bounds
  -- far below 2^31, and GET /api/v2/agents answers it as its int total.
  -- squawk-ignore prefer-bigint-over-int
  sessions integer not null
);

-- agent_roster_keep makes agent_roster the sessions of $1, a roster's stored answer, and
-- agent_roster_state its sent_at $2 and the number of those sessions, in one statement. A session
-- the answer lists twice keeps its last entry, as the roster's index of sessions does
-- (buildRouteRoster). A session that names no state is live, as the roster reads one the release
-- before session states stored (remember, internal/dispatch/api/issue_route_status.go), and the
-- row keeps the session as it was stored. The rows to write are worked out once, by `changed`,
-- a full join of the answer and agent_roster that keeps the pairs which differ; the delete and
-- the insert read only those, and the `where` of the insert's `on conflict` stays as a guard
-- against writing a row that did not change (the roster row's lock serializes every writer, so
-- nothing changes agent_roster between the join and the write).
create function agent_roster_keep(sessions jsonb, sent timestamptz) returns void language sql set work_mem = '64MB' as $$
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

create function agent_roster_kept() returns trigger language plpgsql as $$
begin
  perform agent_roster_keep(new.sessions, new.sent_at);
  return null;
end;
$$;

create function agent_roster_cleared() returns trigger language plpgsql as $$
begin
  delete from agent_roster;
  delete from agent_roster_state;
  return null;
end;
$$;

-- agent_roster_fill is the pass's copy of the roster row stored before this migration's trigger:
-- it makes agent_roster the row's sessions unless the row is a silence, or agent_roster_state
-- already names its sent_at or a later one, and answers how many sessions it copied. It reads the
-- row `for update`, which a concurrent store waits for, so the copy never lands over a newer
-- answer's rows.
create function agent_roster_fill() returns integer language plpgsql as $$
declare
  stored record;
begin
  select answered, sessions, sent_at into stored from route_roster for update;
  if not found then
    return 0;
  end if;
  if not stored.answered or exists (select 1 from agent_roster_state where sent_at >= stored.sent_at) then
    return 0;
  end if;
  perform agent_roster_keep(stored.sessions, stored.sent_at);
  return (select sessions from agent_roster_state);
end;
$$;

create trigger agent_roster_kept after insert or update of answered, sessions, sent_at on route_roster
  for each row when (new.answered) execute function agent_roster_kept();

create trigger agent_roster_cleared after delete on route_roster
  for each row execute function agent_roster_cleared();

create trigger agent_roster_truncated after truncate on route_roster
  for each statement execute function agent_roster_cleared();

-- The read role dispatch_reader reads a table a migration adds only once that migration grants it
-- the table's columns by name, and never a credential (store's dispatch_reader_test.go); a
-- deployment whose migration login cannot make roles makes the role first.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    create role dispatch_reader nologin;
  end if;
exception when duplicate_object or unique_violation then
  null;
end
$$;
grant select (session_id, last_seen, state, session) on agent_roster to dispatch_reader;
grant select (singleton, sent_at, sessions) on agent_roster_state to dispatch_reader;
