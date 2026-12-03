-- 20261203101214_agent_roster.up.sql
--
-- The stored roster's sessions as rows (dispatch://INFRA-7293): agent_roster holds one row for
-- each session of the newest answered roster route_roster (0159) stored, its id, last_seen, state
-- and the session as the listener answered it, so GET /api/v2/agents reads one page of them in
-- one statement through agent_roster_last_seen_session, in the agents list's order (the newest
-- heartbeat first, then the session id byte for byte), where it read every session of the roster
-- and cut the page in Go. agent_roster_state's one row is the sent_at of the roster agent_roster
-- holds, which the page reads in the same statement, so a page is never answered from a roster
-- older than the one its request accepted (internal/dispatch/api/v2_misc.go, listAgentsV2).
--
-- A trigger on route_roster keeps both, for every writer of the row: storeRouteRoster of this
-- build and of the release before it, which stores a newer sent_at only, so the trigger follows
-- the newest answer, and the tests and fixtures that store it with a bare statement. An answer
-- makes agent_roster equal to its sessions in one statement (agent_roster_keep): it inserts the
-- sessions that joined, deletes the ones that left, and updates only the rows whose last_seen,
-- state or session changed, since a heartbeat moves each session's last_seen every 90 s and a
-- store every 5 s then changes a few hundred rows of a fleet of thousands, not every row. A
-- silence or a refill stores no sessions and leaves both tables as they were: the agents list
-- answers 503 then. A delete or a truncate of the roster row empties both, as no roster is then
-- stored. The trigger runs in the roster's own store, so a reader sees the stored answer and its
-- rows together, and a store the database refuses keeps neither.
--
-- The boot's fill (store.FillAgentProjection) copies the row stored before this migration, by
-- agent_roster_fill, below.
create table agent_roster (
  session_id text primary key,
  last_seen bigint not null,
  state text not null,
  session jsonb not null
);
create index agent_roster_last_seen_session on agent_roster (last_seen desc, session_id collate "C");

create table agent_roster_state (
  singleton boolean primary key default true check (singleton),
  sent_at timestamptz not null
);

-- agent_roster_keep makes agent_roster the sessions of $1, a roster's stored answer, and
-- agent_roster_state its sent_at $2, in one statement. A session the answer lists twice keeps
-- its last entry, as the roster's index of sessions does (buildRouteRoster). A session that names
-- no state is live, as the roster reads one the release before session states stored (remember,
-- internal/dispatch/api/issue_route_status.go), and the row keeps the session as it was stored.
create function agent_roster_keep(sessions jsonb, sent timestamptz) returns void language sql as $$
  with listed as (
    select distinct on (coalesce(entry.value->>'session_id', ''))
           coalesce(entry.value->>'session_id', '') as session_id,
           coalesce((entry.value->>'last_seen')::bigint, 0) as last_seen,
           coalesce(nullif(entry.value->>'state', ''), 'live') as state,
           entry.value as session
      from jsonb_array_elements(case when jsonb_typeof($1) = 'array' then $1 else '[]'::jsonb end)
           with ordinality as entry (value, position)
     order by coalesce(entry.value->>'session_id', ''), entry.position desc
  ), gone as (
    delete from public.agent_roster kept
     where not exists (select 1 from listed where listed.session_id = kept.session_id)
  ), joined as (
    insert into public.agent_roster as kept (session_id, last_seen, state, session)
    select session_id, last_seen, state, session from listed
    on conflict (session_id) do update
       set last_seen = excluded.last_seen, state = excluded.state, session = excluded.session
     where (kept.last_seen, kept.state, kept.session) is distinct from (excluded.last_seen, excluded.state, excluded.session)
  )
  insert into public.agent_roster_state (singleton, sent_at) values (true, $2)
  on conflict (singleton) do update set sent_at = excluded.sent_at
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

-- agent_roster_fill is the boot's copy of the roster row stored before this migration's trigger:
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
  return (select count(*) from agent_roster);
end;
$$;

create trigger agent_roster_kept after insert or update of answered, sessions, sent_at on route_roster
  for each row when (new.answered) execute function agent_roster_kept();

create trigger agent_roster_cleared after delete on route_roster
  for each row execute function agent_roster_cleared();

create trigger agent_roster_truncated after truncate on route_roster
  for each statement execute function agent_roster_cleared();
