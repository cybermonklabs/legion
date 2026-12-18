-- 20261218171501_agent_activity.up.sql
--
-- The agents lists' kept counts (dispatch://INFRA-7293): agent_activity holds, for each session
-- that wrote an open ask or an event, how many open asks it has and when its newest event was,
-- the two values GET /api/v1/agents and GET /api/v2/agents answer beside every session. The lists
-- read them by primary key where they used to count every listed session's asks and read its
-- newest event on each request: at 22,890 sessions the newest-event read alone took 91,560 shared
-- buffers and 124 ms a call, and a page of 200 sessions read them for the whole roster first.
--
-- The table is kept by constraint triggers on events, asks and issues.closed_at (20261218171502,
-- 20261218171503 and 20261218171504), each deferred to its transaction's commit as
-- 20261117100015's is, and by the boot's fill (store.FillAgentProjection) for the sessions that
-- wrote before them. Every writer of a row goes through agent_activity_refresh, below, or, for a
-- new event, the one update 20261218171502 says is safe without a count.
--
-- A session keeps its row across leaving and rejoining the roster: the counts are the session's,
-- whatever the listener lists.
create table agent_activity (
  session_id text primary key,
  -- open_asks stays integer: it holds agent_open_asks's count(*)::int, the count the agents lists
  -- answered as an int before this table, and one session holds far fewer than 2^31 open asks.
  -- squawk-ignore prefer-bigint-over-int
  open_asks integer not null default 0,
  last_activity timestamptz
);

-- The fill of agent_activity for the sessions that wrote before the triggers went live, as one
-- row, the fill's keyset cursor: the highest session id the fill has counted, in the order
-- events_session_actor_created_at_idx (0026) and asks_session_author_created_at_id_idx (0025) key
-- them, '' before its first batch. The fill is owed while the row is there, and its last batch,
-- the one that finds no session above the cursor, deletes it, so a boot after the fill has
-- finished reads one empty table and stops. As 20261117100016's row is, it is inserted here
-- whatever events and asks hold: a database created empty owes a fill of nothing, which its
-- first boot's one batch finds and deletes.
create table agent_activity_fill (
  singleton boolean primary key default true check (singleton),
  session_id text not null default ''
);
insert into agent_activity_fill default values;

-- agent_open_asks is the count the agents lists read for one session (agentOpenAskCounts in
-- internal/dispatch/api/agents.go before this release): its open asks on open issues and on
-- project documents, an ask on no issue or on one whose closed_at is null, read from the ask
-- row's state, through asks_session_author_created_at_id_idx (0025), which is partial on a
-- session author.
create function agent_open_asks(of_session text) returns integer language sql stable as $$
  select count(*)::int
    from public.asks a
    left join public.issues i on i.key = a.issue_key
   where a.state = 'open'
     and a.author->>'kind' = 'session'
     and a.author->>'id' = $1
     and (i.key is null or i.closed_at is null)
$$;

-- agent_last_activity is the created_at of one session's newest event, null for none, read as
-- the agents lists read it before this release (agentLastActivityQuery): an ordered read of
-- events_session_actor_created_at_idx (0026), partial on a session actor, that stops at its
-- first row.
create function agent_last_activity(of_session text) returns timestamptz language sql stable as $$
  select e.created_at
    from public.events e
   where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
   order by e.created_at desc
   limit 1
$$;

-- agent_activity_refresh counts each named session again and writes its row: the one way a row's
-- counts are written but a new event's (20261218171502's update). It takes the session's
-- row before it counts, an existing one `for update` and a missing one by inserting it, and then
-- counts in a statement of its own, whose snapshot is taken once the row is its own. So a second
-- writer of the same session waits at that row until the first commits, and counts with the
-- first one's change committed: two writers of one session never both count from before the
-- other's change, and whichever commits last writes a count that holds both. The loop is how the
-- row is taken whatever another writer is doing with it: `for update` waits for a writer that
-- holds the row and finds nothing where that writer deleted it, and the insert waits for a writer
-- that is inserting it and inserts nothing where that writer committed it, so each turn either
-- holds the row or meets a writer that has finished.
--
-- A session with no open ask and no event has its row deleted, so the table holds only the
-- sessions with something to show, which a missing row reads as the same zero, and the end-to-end
-- reset, which deletes events and asks, leaves no row behind. The ids are taken in sorted order,
-- distinct and without null, so two writers of the same sessions take their rows in one order.
create function agent_activity_refresh(sessions text[]) returns void language plpgsql as $$
declare
  counted text;
  asked integer;
  active timestamptz;
begin
  for counted in select distinct listed from unnest(sessions) listed where listed is not null order by 1 loop
    loop
      perform 1 from agent_activity where session_id = counted for update;
      exit when found;
      insert into agent_activity (session_id) values (counted) on conflict (session_id) do nothing;
      exit when found;
    end loop;
    select agent_open_asks(counted), agent_last_activity(counted) into asked, active;
    if asked = 0 and active is null then
      delete from agent_activity where session_id = counted;
    else
      update agent_activity set open_asks = asked, last_activity = active
       where session_id = counted and (open_asks, last_activity) is distinct from (asked, active);
    end if;
  end loop;
end;
$$;

-- agent_activity_fill_batch is one batch of the boot's fill (store.FillAgentProjection): it
-- takes the next `size` sessions above the cursor that wrote an event or an ask, in id order,
-- counts each again through agent_activity_refresh, moves the cursor to the last of them and
-- answers how many it took. A batch that finds no session above the cursor deletes the row and
-- answers 0, and so does a batch that finds no row, the fill being done.
--
-- The cursor row is read `for update`, so two processes filling at once take different batches:
-- the second waits for the first's batch to commit and then reads the cursor it moved, or no row.
-- The batch writes as the triggers write, through the refresh, so a row a trigger wrote while the
-- fill runs is counted again from what is committed by the time the batch holds that row, never
-- replaced by a count from before it; a batch run twice writes nothing the second time. The next
-- sessions are each index's next distinct ids above the cursor, so a batch starts where the last
-- one stopped instead of counting past it, and the union of the two lists' first `size` is the
-- first `size` of the sessions either holds.
create function agent_activity_fill_batch(size integer) returns integer language plpgsql as $$
declare
  passed text;
  batch text[];
begin
  select session_id into passed from agent_activity_fill for update;
  if not found then
    return 0;
  end if;
  select coalesce(array_agg(taken.session_id order by taken.session_id), '{}') into batch
    from (
      select listed.session_id
        from (
          (select distinct e.actor->>'id' as session_id
             from events e
            where e.actor->>'kind' = 'session' and e.actor->>'id' > passed
            order by 1
            limit size)
          union
          (select distinct a.author->>'id'
             from asks a
            where a.author->>'kind' = 'session' and a.author->>'id' > passed
            order by 1
            limit size)
        ) listed
       order by listed.session_id
       limit size
    ) taken;
  if cardinality(batch) = 0 then
    delete from agent_activity_fill;
    return 0;
  end if;
  perform agent_activity_refresh(batch);
  update agent_activity_fill set session_id = batch[cardinality(batch)];
  return cardinality(batch);
end;
$$;
