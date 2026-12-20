-- 20261218171501_agent_activity.up.sql
--
-- The agents lists' kept counts (dispatch://INFRA-7293): agent_activity holds, for each session
-- that wrote an open ask or an event, how many open asks it has and when its newest event was,
-- the two values GET /api/v1/agents and GET /api/v2/agents answer beside every session. The lists
-- read them by primary key where they used to count every listed session's asks and read its
-- newest event on each request: at 22,890 sessions the newest-event read alone took 91,560 shared
-- buffers and 124 ms a call, and a page of 200 sessions read them for the whole roster first.
--
-- The table is kept by triggers on events, asks and issues.closed_at (20261218171502,
-- 20261218171503 and 20261218171504), and by the boot's fill (store.FillAgentProjection) for the
-- sessions that wrote before them. Each write those triggers watch fires two: an immediate one,
-- which records what its row owes in the transaction's owed set (agent_activity_owe), and a
-- constraint trigger deferred to the commit, as 20261117100015's is, which settles that set
-- (kept_values_settle). Every writer of a row goes through agent_activity_refresh, below, or, for
-- a session owed new events alone, the one update kept_values_settle says is safe without a count.
--
-- A session keeps its row across leaving and rejoining the roster: the counts are the session's,
-- whatever the listener lists.
--
-- Both tables are new and declare no foreign key, and the migration writes no row of another
-- table: creating its language sql functions takes ACCESS SHARE on asks, issues and events, which
-- their bodies name, until it commits in milliseconds, and that waits only behind a holder of
-- ACCESS EXCLUSIVE on one of them. The release before neither reads nor writes the new tables.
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
-- counts are written but a new event's (kept_values_settle's update, below). It takes the
-- session's row before it counts, an existing one `for update` and a missing one by inserting it,
-- and then counts in a statement of its own, whose snapshot is taken once the row is its own. So a
-- second writer of the same session waits at that row until the first commits, and counts with the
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
-- distinct and without null, the order kept_values_settle takes its sessions in, so two writers of
-- the same sessions take their rows in one order.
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

-- kept_values_owed_ready readies the owed sets of the two kept values, agent_activity's and
-- 20261218171506's user_agent_unread's: what the transaction's writes owe each, written by the
-- immediate triggers and settled at the commit by kept_values_settle. Each set is a temporary
-- table, the connection's own, made on its first write and emptied at each commit
-- (`on commit delete rows`), whose primary key merges a debt owed twice, so a statement that
-- writes a thousand rows of one session owes it one count. A debt owed again inserts nothing and
-- updates nothing (`on conflict do nothing`): within one transaction no version of a row can be
-- pruned, so a row updated for each row a statement writes grows a chain that every later
-- conflict walks, once for each row. user_agent_unread's debt is three sets: the pairs owed a
-- count (user_agent_unread_owed); the messages whose roots the settle resolves afresh, guards and
-- counts (user_agent_unread_seeds, 20261218171506's user_agent_unread_owe_seed); and the first old
-- parent of each message the transaction moved, retargeted or deleted, or the mark of a reply it
-- inserted (user_agent_unread_parents, 20261218171507), which the settle reads and never deletes,
-- so it lasts to the commit and a later settle of the same transaction climbs by it too. Being rows
-- of temporary tables, all of it rolls back with the savepoint that wrote it. It marks the
-- transaction as owing in the setting dispatch.kept_values_owed, local to the transaction
-- (set_config's is_local), which a rollback to a savepoint takes back with the rows the savepoint
-- undid. A settle that finds it unset returns at once: a read of the set would instead pass over
-- every row an earlier settle deleted, which stay in the table until the commit, once for each row
-- the transaction wrote.
create function kept_values_owed_ready() returns void language plpgsql as $$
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

-- agent_activity_owe records in the transaction's owed set that of_session's row is owed a count
-- (agent_activity_refresh) where recount is true, or else, for a new event, its newest activity.
-- Each kind of debt is a row of its own, so a session owed both holds two, and a count covers
-- the other. A null session owes nothing.
create function agent_activity_owe(of_session text, recount boolean) returns void language plpgsql as $$
begin
  if of_session is null then
    return;
  end if;
  perform kept_values_owed_ready();
  insert into pg_temp.agent_activity_owed (session_id, counted) values (of_session, recount)
    on conflict do nothing;
end;
$$;

-- kept_values_settle is the function of every deferred trigger of the two kept values
-- (20261218171502 to 20261218171504 and 20261218171507 to 20261218171510). The first to fire in a
-- transaction takes every key the owed sets hold and settles them, in this order:
-- priority_members_lock, then user_agent_unread's ancestry guards, then agent_activity's sessions
-- in sorted order, then user_agent_unread's (login, session_id) pairs in sorted order, the orders
-- of agent_activity_refresh and user_agent_unread_refresh. Each lock and row it takes stays held to
-- the commit, so two transactions take what they share in one order, whatever order their writes
-- came in, and, taken at the commit, after every lock the transaction's statements took. Every
-- later trigger of the transaction finds nothing owed and returns.
--
-- priority_members_lock (priority_members_lock_shared, 20261206010100: shared, or exclusive in a
-- transaction a twin marked) comes first, as events_session_title takes it before a session's title
-- row: a holder of that lock locks the kept rows of its own sessions at its commit, so no
-- transaction may hold such a row while it waits for the lock (20261206010101's commentary on the
-- lock). A transaction that appends an event of a session on one issue beside the same session's
-- child made under a member would otherwise lock the session's agent_activity row in its settle,
-- then wait for the lock in events_session_title, while the child's transaction holds the lock and
-- waits for that row.
--
-- Beside the rows that 20261206010101's commentary lists, a holder of the lock so locks at its
-- commit the agent_activity rows of the sessions it writes for and the user_agent_unread rows of
-- the pairs it owes, which a write of the same session on another issue reaches too. And an event
-- of a session takes the lock at its commit whatever its owner and whether or not its origin
-- carries a title, where that commentary has an event of a session whose origin carries no title
-- take it only where it is an issue's; so does a person's write of a read mark, a Clear or a
-- read-by-id row, any reply's insert, and a delete of a direct message or a reply or an update of
-- a message's created_at, author, in_reply_to, target or issue_key, each of which owes a kept
-- unread count.
-- A transaction takes a session's kept rows before its title row: every event that queues
-- events_session_title queues agent_activity_event_written_settled too, whose condition, a
-- session's event, holds wherever the title's does and whose name sorts first on the row, and no
-- server path fires a deferred trigger before its commit. graphcensus's
-- TestAStatusPatchAndACommentOfOneSessionCommitAtOnce and
-- TestAChildMadeUnderAMemberAndACommentOfOneSessionCommitAtOnce hold both of that commentary's
-- forms for the kept rows too: each fires the second transaction's deferred triggers in the order
-- its commit fires them (set constraints … immediate), once up to the trigger the test names and
-- once all of them, so a trigger whose name sorts before another's on one row, as
-- agent_activity_event_written_settled sorts before events_session_title on an event's, is fired
-- before it, as a commit fires it.
--
-- The ancestry guards. A count of user_agent_unread depends on the direct message a reply's chain
-- of in_reply_to reaches, so a write under a thread and a change of the thread's ancestry (a
-- message's in_reply_to, a root's target, author or issue_key, or a delete) must not both count
-- from before the other's change: a reply inserted under a root while another transaction moves
-- that root to another session resolves the old session from the committed chain, and the move
-- counts the new session without the reply. So such writes owe seeds beside their pairs
-- (20261218171507, 20261218171510): messages whose roots the settle resolves afresh, guards and
-- counts. A guard names a root, never every ancestor, since every chain ends at its root: the root
-- a seed's chain reaches, or, where it runs into a cycle of in_reply_to, the least id among the
-- cycle's own members (user_agent_unread_root_of). A change of ancestry takes its guards
-- exclusive; a reply's insert, an update of created_at alone and a read by id take theirs shared,
-- so they do not wait on each other through the guards and still serialise on the kept pair row,
-- as before. A stripe needed both ways is taken once, exclusive. A transaction that owes no seed
-- takes no guard.
--
-- A change of ancestry also guards its old representative: the root or cycle its message's chain
-- reached before the transaction, which the settle finds by climbing from the message in the old
-- view (user_agent_unread_link), through the first old parent the transaction saved for each
-- message it changed or deleted, and stopping at a reply it inserted. This transaction holds the row
-- lock of every message it changed, so a saved first old parent is still that message's committed
-- parent, and every other message shows its latest committed parent in the discovery's fresh
-- snapshot, so the climb is the committed chain a concurrent writer resolves: a cycle the change
-- breaks included, whose representative no climb in the transaction's own view reaches, and a cycle
-- another transaction closed through the changed message after its statement.
--
-- Each root maps to one of 256 stripes (user_agent_unread_stripe) of an advisory namespace of its
-- own, (hashtext('dispatch-user-agent-unread-roots'), stripe), whose class key no other lock's
-- equals, and a settle takes its stripes in ascending order, so no two wait for each other in a
-- cycle through them; two roots on one stripe only serialise. The 256 bound one transaction's
-- guard locks: max_locks_per_transaction sizes one lock table the whole server shares, and a
-- served bulk write, such as marking thousands of threads read (markInboxReadThreads), would
-- otherwise take one lock per root.
--
-- The guards are taken in a block of their own (begin … exception), whose rollback gives back that
-- attempt's guards and keeps the settle's local variables. Each attempt takes the whole set it
-- knows, in ascending order, empty at first, and then runs discovery (user_agent_unread_discovered)
-- as a statement of its own, volatile, so it reads a snapshot taken once the guards are held,
-- whether or not the settle waited for one: a change can commit between this transaction's
-- statement and its settle without the settle ever waiting. Where discovery names a stripe the set
-- lacks, or needs one exclusive that the set holds shared, the settle takes the larger set again,
-- after the block raises its own SQLSTATE and rolls back where the attempt held any guard; it never
-- raises a stripe it holds in place. The set only grows, each stripe entering once and becoming
-- exclusive once, so it is stable within 512 expansions. Then the guards stay held to the commit,
-- and the settle counts the pairs owed at the statements and the pairs of the roots the last
-- discovery found, and takes no row of messages under the guards. A snapshot per statement is READ
-- COMMITTED's: under another isolation the discovery would miss a change committed while the
-- settle waited, so a settle owing seeds refuses it with SQLSTATE 55000
-- (object_not_in_prerequisite_state, as priority_members_recompute does). The fill
-- (user_agent_unread_fill_batch) counts pairs alone and takes no guard.
--
-- A stripe an earlier settle of the same transaction took shared stays held, and a later need of
-- it exclusive asks PostgreSQL to raise it in place, under PostgreSQL's own deadlock detection.
-- Only a transaction that sets its constraints immediate and writes again reaches that: no server
-- path fires a deferred trigger before its commit, and no deferred trigger that fires after the
-- first settle of a commit writes messages or user_agent_reply_read, so a served commit settles its
-- seeds once.
--
-- Where a transaction sets its constraints immediate, each deferred trigger fires at the end of
-- its statement right after its row's immediate one, since Postgres fires a row's triggers in name
-- order and each immediate trigger's name sorts before its deferred one's: the settle then settles
-- what that row owes, and a later write owes again and is settled in turn.
--
-- A session owed new events alone takes no count of its asks. Its newest activity is its newest
-- event's (agent_last_activity, one index entry), which the settle reads once it holds the
-- session's row `for update`, the lock a written row holds to the commit: a writer that held the
-- row, having deleted or moved the newest event and counted the row again, has then committed, and
-- the read sees what it left. The settle sets the row to that time where it is later (or the row
-- has none), and otherwise writes no new version of the row. A writer that deletes an event after
-- the read counts the row again at its own commit, under the same lock. A session with no row is
-- counted whole, since the row it lacks may be one the fill owes.
--
-- user_agent_unread_refresh and user_agent_unread_discovered are 20261218171506's: until
-- 20261218171507 creates the first trigger that owes a pair or a seed, those sets stay empty and
-- the settle calls neither.
create function kept_values_settle() returns trigger language plpgsql as $$
declare
  owed record;
  active timestamptz;
  guard_class constant integer := pg_catalog.hashtext('dispatch-user-agent-unread-roots');
  held_stripes integer[] := '{}';
  held_exclusive boolean[] := '{}';
  next_stripes integer[];
  next_exclusive boolean[];
  found_logins text[] := '{}';
  found_sessions text[] := '{}';
  stripe_index integer;
  holding boolean;
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') <> 'on' then
    return null;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_owed', '', true);
  perform public.priority_members_lock_shared();
  perform 1 from pg_temp.user_agent_unread_seeds limit 1;
  if found then
    if pg_catalog.current_setting('transaction_isolation') <> 'read committed' then
      raise exception
        'kept_values_settle settles a write of messages or user_agent_reply_read only under READ COMMITTED isolation (got %): under a fixed snapshot its discovery would miss a change committed while it waited on a guard',
        pg_catalog.current_setting('transaction_isolation')
        using errcode = 'object_not_in_prerequisite_state';
    end if;
    loop
      begin
        for stripe_index in 1 .. pg_catalog.cardinality(held_stripes) loop
          if held_exclusive[stripe_index] then
            perform pg_catalog.pg_advisory_xact_lock(guard_class, held_stripes[stripe_index]);
          else
            perform pg_catalog.pg_advisory_xact_lock_shared(guard_class, held_stripes[stripe_index]);
          end if;
        end loop;
        with fresh as materialized (
          select d.guard_stripe, d.guard_exclusive, d.owed_login, d.owed_session
            from public.user_agent_unread_discovered() d
        ), merged as (
          select wanted.stripe, bool_or(wanted.exclusive_guard) as exclusive_guard
            from (
              select held.stripe, held.exclusive_guard
                from unnest(held_stripes, held_exclusive) as held(stripe, exclusive_guard)
              union all
              select fresh.guard_stripe, fresh.guard_exclusive from fresh
            ) wanted
           group by wanted.stripe
        ), counted as (
          select distinct fresh.owed_login, fresh.owed_session from fresh where fresh.owed_login is not null
        )
        select coalesce((select array_agg(merged.stripe order by merged.stripe) from merged), '{}'),
               coalesce((select array_agg(merged.exclusive_guard order by merged.stripe) from merged), '{}'),
               coalesce((select array_agg(counted.owed_login order by counted.owed_login, counted.owed_session) from counted), '{}'),
               coalesce((select array_agg(counted.owed_session order by counted.owed_login, counted.owed_session) from counted), '{}')
          into next_stripes, next_exclusive, found_logins, found_sessions;
        exit when next_stripes = held_stripes and next_exclusive = held_exclusive;
        holding := pg_catalog.cardinality(held_stripes) > 0;
        held_stripes := next_stripes;
        held_exclusive := next_exclusive;
        if holding then
          raise exception 'the ancestry guards grew' using errcode = 'UAG01';
        end if;
      exception when sqlstate 'UAG01' then
        null;
      end;
    end loop;
    delete from pg_temp.user_agent_unread_seeds;
  end if;
  for owed in
    with taken as (delete from pg_temp.agent_activity_owed returning session_id, counted)
    select session_id, bool_or(counted) as counted from taken group by session_id order by session_id
  loop
    if owed.counted then
      perform agent_activity_refresh(array[owed.session_id]);
      continue;
    end if;
    perform 1 from agent_activity where session_id = owed.session_id for update;
    if not found then
      perform agent_activity_refresh(array[owed.session_id]);
      continue;
    end if;
    active := agent_last_activity(owed.session_id);
    update agent_activity set last_activity = active
     where session_id = owed.session_id and (last_activity is null or last_activity < active);
  end loop;
  for owed in
    with taken as (delete from pg_temp.user_agent_unread_owed returning login, session_id)
    select taken.login, taken.session_id from taken
    union
    select discovered.login, discovered.session_id
      from unnest(found_logins, found_sessions) as discovered(login, session_id)
    order by 1, 2
  loop
    perform user_agent_unread_refresh(array[owed.login], array[owed.session_id]);
  end loop;
  return null;
end;
$$;
