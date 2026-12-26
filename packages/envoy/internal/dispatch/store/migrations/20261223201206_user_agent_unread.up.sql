-- 20261223201206_user_agent_unread.up.sql
--
-- Each person's kept count of each session's unread direct replies:
-- user_agent_unread holds one row for each (canonical login, session_id) whose unread reply count
-- under unreadDirectRepliesCTE (internal/dispatch/api/unread_replies.go) is above zero, so
-- GET /api/v1/me/agents/state and GET /api/v2/me/marks read it by primary key where they used to
-- walk every direct thread and every reply under it on each request.
--
-- The table is kept by triggers on messages, user_agent_read, user_agent_state and
-- user_agent_reply_read (20261223201207 through 20261223201210), each in a migration of its own,
-- and by the user-agent-unread-fill release pass (store.FillUserAgentUnread), which
-- envoy-dispatch migrate or a step-off boot runs, for what was stored before them. Each write
-- those triggers watch fires two, as 20261223201201's do: an immediate one owes the pairs its row
-- can move a count (user_agent_unread_owe) and, for a write of messages or user_agent_reply_read,
-- the messages whose roots decide those pairs (user_agent_unread_owe_seed), and a constraint
-- trigger deferred to the commit settles them (kept_values_settle), resolving those roots afresh
-- under guards of their own. Every writer counts through user_agent_unread_refresh under the pair's
-- row lock, so concurrent writers of one pair never lose a change.
--
-- Both tables are new and declare no foreign key; the release before neither reads nor writes
-- them.
create table user_agent_unread (
  login text not null,
  session_id text not null,
  -- unread stays integer: it holds user_agent_unread_count's count, the unread count the walk it
  -- replaces answered as an int, and one pair holds far fewer than 2^31 replies.
  -- squawk-ignore prefer-bigint-over-int
  unread integer not null check (unread > 0),
  primary key (login, session_id)
);

-- The fill of user_agent_unread for the direct threads stored before the triggers went live, as
-- one row, the fill's keyset cursor: the highest (login, session_id) pair the fill has counted in
-- messages_direct_roots (0051) order, ('', '') before its first batch. The fill is owed while the
-- row is there, and its last batch, the one that finds no pair above the cursor, deletes it, so a
-- run of the pass after the fill has finished reads one empty table and stops. Inserted here
-- whatever messages holds, as 20261223201201's cursor is.
create table user_agent_unread_fill (
  singleton boolean primary key default true check (singleton),
  login text not null default '',
  session_id text not null default ''
);
insert into user_agent_unread_fill default values;

-- user_agent_unread_count is the walk of unreadDirectRepliesCTE (api/unread_replies.go) narrowed
-- to one canonical login and one session: the session's own replies anywhere under a direct root
-- this viewer targeted at that session, newer than the later of their read mark and Clear, and
-- not read by id. Keeping `target like 'session:%'` beside `target = 'session:' || $2` implies
-- messages_direct_roots' partial predicate so the planner always reads that index.
--
-- It reads the Clear (user_agent_state) by the canonical login $1, where the walk reads it by the
-- raw actor id $2. The two agree on the assumption that every Clear's login is already
-- canonical: the one writer of Clears keys it on the actor id as written (putUserAgentState,
-- internal/dispatch/api/state.go), and every identity names a person by a lowercase login, which
-- TestClearIsKeyedOnTheCanonicalPerson (internal/dispatch/api/direct_messages_test.go) holds. A
-- Clear stored under a login that is not lower case would count for the walk and not for this
-- function, and so not for the kept counts.
create function user_agent_unread_count(of_login text, of_session text) returns integer language sql stable as $$
  with recursive direct_roots as (
    select id as root_id
      from public.messages
     where issue_key is null
       and in_reply_to is null
       and target like 'session:%'
       and target = 'session:' || $2
       and author->>'kind' = 'user'
       and lower(author->>'id') = $1
  ),
  direct_thread as (
    select m.id, m.author, m.created_at
      from public.messages m
      join direct_roots on m.in_reply_to = direct_roots.root_id
    union all
    select m.id, m.author, m.created_at
      from public.messages m
      join direct_thread on m.in_reply_to = direct_thread.id
  ),
  mark as (
    select greatest(
      (select read_through from public.user_agent_read where login = $1 and session_id = $2),
      (select cleared_before from public.user_agent_state where login = $1 and session_id = $2)
    ) as at
  )
  select count(*)::int
    from direct_thread
    cross join mark
   where direct_thread.author->>'kind' = 'session'
     and direct_thread.created_at > coalesce(mark.at, '-infinity'::timestamptz)
     and not exists (
       select 1 from public.user_agent_reply_read r
        where r.login = $1 and r.reply_id = direct_thread.id
     )
$$;

-- user_agent_unread_link is one step of a climb up in_reply_to: the parent of the message of_node,
-- and whether the climb ends there with no root (link_ends). The fresh view reads messages in the
-- statement's snapshot, where a missing message ends the climb. The old view reads a message the
-- transaction saved (user_agent_unread_parents, 20261223201207) from that row instead: by its first
-- old parent, for one the transaction moved, retargeted or deleted, or as an end, for a reply it
-- inserted, which has no chain before the transaction.
create function user_agent_unread_link(of_node uuid, old_view boolean, out link_parent uuid, out link_ends boolean)
language plpgsql stable as $$
declare
  saved_inserted boolean;
begin
  if old_view then
    select p.parent, p.inserted into link_parent, saved_inserted
      from pg_temp.user_agent_unread_parents p
     where p.node = of_node;
    if found then
      link_ends := saved_inserted;
      return;
    end if;
  end if;
  select m.in_reply_to into link_parent from public.messages m where m.id = of_node;
  link_ends := not found;
end;
$$;

-- user_agent_unread_root_of climbs from start_id by user_agent_unread_link, however deep, and
-- answers the root it reaches; where the climb runs into a cycle, the least id among the cycle's
-- own members, never a message on the way into it, so every climb into one cycle answers one id;
-- and null where the climb ends with no root. It finds the cycle without remembering every id it
-- passed: it keeps one id, and moves it up to where the climb stands each time the steps since the
-- last move reach a power of two (Brent's cycle detection), so it takes fewer than three steps for
-- each message it reaches; it then walks the cycle once from the id it kept, which is on it, for
-- its least member. It is the one definition of a cycle's representative: the pairs owed at a
-- statement (user_agent_unread_pair_of) climb through it, and so does the settle's discovery for
-- a cycle (user_agent_unread_roots).
create function user_agent_unread_root_of(start_id uuid, old_view boolean) returns uuid language plpgsql stable as $$
declare
  v_id uuid := start_id;
  v_link record;
  v_mark uuid;
  v_least uuid;
  v_steps integer := 0;
  v_reach integer := 1;
begin
  loop
    select l.link_parent, l.link_ends into v_link from public.user_agent_unread_link(v_id, old_view) l;
    if v_link.link_ends then
      return null;
    end if;
    if v_link.link_parent is null then
      return v_id;
    end if;
    if v_least is not null then
      if v_link.link_parent = v_mark then
        return v_least;
      end if;
      v_least := least(v_least, v_link.link_parent);
      v_id := v_link.link_parent;
    elsif v_link.link_parent = v_mark then
      v_least := v_mark;
      v_id := v_mark;
    else
      v_id := v_link.link_parent;
      v_steps := v_steps + 1;
      if v_steps = v_reach then
        v_mark := v_id;
        v_steps := 0;
        v_reach := v_reach * 2;
      end if;
    end if;
  end loop;
end;
$$;

-- user_agent_unread_direct_pair is the (canonical login, session_id) pair of the message of_root
-- where it is, in the statement's snapshot, a person's direct message to a session, and two nulls
-- otherwise.
create function user_agent_unread_direct_pair(of_root uuid, out pair_login text, out pair_session text)
language plpgsql stable as $$
begin
  select lower(m.author->>'id'), substr(m.target, length('session:') + 1)
    into pair_login, pair_session
    from public.messages m
   where m.id = of_root
     and m.in_reply_to is null
     and m.issue_key is null
     and m.target like 'session:%'
     and m.author->>'kind' = 'user';
end;
$$;

-- user_agent_unread_pair_of answers the (canonical login, session_id) pair a message counts for:
-- the message's own pair when it is a root, a person's direct message to a session, and the pair of
-- its root (user_agent_unread_root_of, read by user_agent_unread_direct_pair) when it is a reply,
-- or no row otherwise, a reply whose climb runs into a cycle included, as the walk down from the
-- roots (user_agent_unread_count) never reaches such a reply either. The triggers on messages call
-- it for the row before a change.
create function user_agent_unread_pair_of(in_reply_to uuid, issue_key text, target text, author jsonb)
returns table(login text, session_id text) language sql stable as $$
  select lower($4->>'id'), substr($3, length('session:') + 1)
   where $1 is null and $2 is null and $3 like 'session:%' and $4->>'kind' = 'user'
  union all
  select pair.pair_login, pair.pair_session
    from public.user_agent_unread_direct_pair(public.user_agent_unread_root_of($1, false)) pair
   where $1 is not null and pair.pair_login is not null
$$;

-- user_agent_unread_refresh counts each named (login, session_id) pair again under the pair's row
-- lock and keeps a row only where the count is above zero. The lock loop is agent_activity_refresh's
-- (20261223201201): take an existing row `for update`, or insert a row of 1 and take it, then
-- count in a statement of its own whose snapshot sees every committed writer that held the row
-- before this one. Pairs are taken distinct, without nulls, and in sorted (login, session_id)
-- order, the order kept_values_settle takes its pairs in, so two writers touching the same pairs
-- take their locks in one order.
create function user_agent_unread_refresh(logins text[], sessions text[]) returns void language plpgsql as $$
declare
  pair record;
  counted integer;
begin
  for pair in
    select distinct l, s
      from unnest(logins, sessions) as listed(l, s)
     where l is not null and s is not null
     order by 1, 2
  loop
    loop
      perform 1 from public.user_agent_unread where login = pair.l and session_id = pair.s for update;
      exit when found;
      insert into public.user_agent_unread (login, session_id, unread)
        values (pair.l, pair.s, 1)
        on conflict (login, session_id) do nothing;
      exit when found;
    end loop;
    counted := public.user_agent_unread_count(pair.l, pair.s);
    if counted <= 0 then
      delete from public.user_agent_unread where login = pair.l and session_id = pair.s;
    else
      update public.user_agent_unread set unread = counted
       where login = pair.l and session_id = pair.s;
    end if;
  end loop;
end;
$$;

-- user_agent_unread_owe records in the transaction's owed set (kept_values_owed_ready,
-- 20261223201201) that the pair (of_login, of_session) is owed a count, which kept_values_settle
-- makes at the commit through user_agent_unread_refresh, once however many rows owed it. A pair
-- with a null part owes nothing.
create function user_agent_unread_owe(of_login text, of_session text) returns void language plpgsql as $$
begin
  if of_login is null or of_session is null then
    return;
  end if;
  perform public.kept_values_owed_ready();
  insert into pg_temp.user_agent_unread_owed (login, session_id) values (of_login, of_session)
    on conflict (login, session_id) do nothing;
end;
$$;

-- user_agent_unread_owe_seed records in the transaction's owed set (kept_values_owed_ready,
-- 20261223201201) a message whose guard kept_values_settle takes at the commit: of_seed is the
-- message; of_reader the login of a reply read by id, whose root's pair counts only where it is
-- that login's, or '' for any; of_exclusive whether the guard of its root is taken exclusive;
-- of_old_view whether the root is the one the message's chain reached before the transaction
-- (user_agent_unread_link's old view) rather than the one it reaches now. An old-view seed taken
-- shared is an inserted reply's publication: its old view ends at its inserted mark, so it has no
-- root and guards the reply's own id (user_agent_unread_discovered). A null seed owes nothing.
create function user_agent_unread_owe_seed(of_seed uuid, of_reader text, of_exclusive boolean, of_old_view boolean)
returns void language plpgsql as $$
begin
  if of_seed is null then
    return;
  end if;
  perform public.kept_values_owed_ready();
  insert into pg_temp.user_agent_unread_seeds (seed, reader, exclusive_guard, old_view)
    values (of_seed, of_reader, of_exclusive, of_old_view)
    on conflict do nothing;
end;
$$;

-- user_agent_unread_stripe is the stripe of the guard of of_id, a root's or cycle's id or the id
-- of a message inserted or read by id while it has no root: one of 256, the low eight bits of its
-- hash (abs of a bigint hash overflows on the least one).
create function user_agent_unread_stripe(of_id uuid) returns integer language sql immutable as $$
  select (pg_catalog.hashtextextended($1::text, 0) & 255)::integer
$$;

-- user_agent_unread_roots answers, for each distinct seed of the owed set in one view, the root or
-- cycle user_agent_unread_root_of would answer for it, from one pass over the statement's
-- snapshot. It reads each message the seeds' climbs pass once (`union` drops a message a second
-- climb reaches, and so ends at a cycle), then climbs those rows in memory, stopping at any
-- message an earlier climb resolved, so a chain, a cycle and the tails into it are resolved once
-- however many seeds lie on them: the end-to-end reset's delete of every message, which owes each
-- one, costs a bounded number of source-link visits per message. A climb that meets itself is in
-- a cycle, which user_agent_unread_root_of walks once for all of them.
create function user_agent_unread_roots(old_view boolean) returns table(start_id uuid, root_id uuid)
language plpgsql stable as $$
declare
  nodes uuid[];
  parents integer[];
  ends boolean[];
  starts_here boolean[];
  visited integer[];
  resolved boolean[];
  roots uuid[];
  path integer[];
  node_count integer;
  current_index integer;
  path_count integer;
  representative uuid;
begin
  with recursive starts as (
    select distinct s.seed from pg_temp.user_agent_unread_seeds s
     where s.old_view = user_agent_unread_roots.old_view
  ),
  linked(node, parent, ends) as (
    select starts.seed, link.link_parent, link.link_ends
      from starts
      cross join lateral public.user_agent_unread_link(starts.seed, user_agent_unread_roots.old_view) link
    union
    select linked.parent, link.link_parent, link.link_ends
      from linked
      cross join lateral public.user_agent_unread_link(linked.parent, user_agent_unread_roots.old_view) link
     where linked.parent is not null and not linked.ends
  ),
  numbered as materialized (
    select linked.node, linked.parent, linked.ends, (row_number() over ())::integer as position
      from linked
  )
  select array_agg(n.node order by n.position),
         array_agg(coalesce(p.position, 0) order by n.position),
         array_agg(n.ends order by n.position),
         array_agg(s.seed is not null order by n.position)
    into nodes, parents, ends, starts_here
    from numbered n
    left join numbered p on p.node = n.parent
    left join starts s on s.seed = n.node;
  node_count := coalesce(cardinality(nodes), 0);
  if node_count = 0 then
    return;
  end if;
  visited := array_fill(0, array[node_count]);
  resolved := array_fill(false, array[node_count]);
  roots := array_fill(null::uuid, array[node_count]);
  path := array_fill(0, array[node_count]);
  for seed_index in 1 .. node_count loop
    if not starts_here[seed_index] then
      continue;
    end if;
    current_index := seed_index;
    path_count := 0;
    loop
      if resolved[current_index] then
        representative := roots[current_index];
        exit;
      end if;
      if visited[current_index] = seed_index then
        representative := public.user_agent_unread_root_of(nodes[current_index], old_view);
        exit;
      end if;
      visited[current_index] := seed_index;
      path_count := path_count + 1;
      path[path_count] := current_index;
      if ends[current_index] then
        representative := null;
        exit;
      end if;
      if parents[current_index] = 0 then
        representative := nodes[current_index];
        exit;
      end if;
      current_index := parents[current_index];
    end loop;
    for path_index in 1 .. path_count loop
      resolved[path[path_index]] := true;
      roots[path[path_index]] := representative;
    end loop;
    start_id := nodes[seed_index];
    root_id := roots[seed_index];
    return next;
  end loop;
end;
$$;

-- user_agent_unread_discovered is kept_values_settle's discovery: for each seed of the owed set,
-- the guard it needs now and the pair it counts. A seed with a root or cycle
-- (user_agent_unread_roots, in the seed's view) guards its stripe, exclusive where the seed says,
-- and counts the root's pair, where the root is a direct message now and, for a reply read by id,
-- that pair's login is the reader's. A read by id takes its guard whatever the root's login, since
-- a change of the root's author can make the read count. A seed with no root guards the stripe of
-- its own id: shared for an inserted reply's old view, which ends at its inserted mark, and
-- exclusive for a read by id of a message that is not there, so a transaction inserting that id
-- and the read never both settle without seeing the other. It is volatile, and
-- user_agent_unread_guard runs it as a statement of its own, so each call reads a snapshot taken
-- after every guard held by then.
create function user_agent_unread_discovered()
returns table(guard_stripe integer, guard_exclusive boolean, owed_login text, owed_session text)
language plpgsql volatile as $$
begin
  return query
    with walked as materialized (
      select r.start_id, r.root_id, false as old_view from public.user_agent_unread_roots(false) r
      union all
      select r.start_id, r.root_id, true from public.user_agent_unread_roots(true) r
    )
    select public.user_agent_unread_stripe(w.root_id),
           s.exclusive_guard,
           case when s.reader = '' or d.pair_login = s.reader then d.pair_login end,
           case when s.reader = '' or d.pair_login = s.reader then d.pair_session end
      from pg_temp.user_agent_unread_seeds s
      join walked w on w.start_id = s.seed and w.old_view = s.old_view
      cross join lateral public.user_agent_unread_direct_pair(w.root_id) d
     where w.root_id is not null
    union all
    select public.user_agent_unread_stripe(s.seed),
           s.exclusive_guard or not s.old_view,
           null::text, null::text
      from pg_temp.user_agent_unread_seeds s
      join walked w on w.start_id = s.seed and w.old_view = s.old_view
     where w.root_id is null;
end;
$$;

-- user_agent_unread_guard takes kept_values_settle's guards, on the roots of the seeds the
-- transaction owes and on the ids of the seeds that have none (20261223201201 says why, and where
-- they fall in the settle's lock order), deletes those seeds, and answers the pairs their roots
-- name, which the settle counts beside the pairs owed at
-- the statements. It needs a snapshot per statement, READ COMMITTED's: under a fixed one its
-- discovery would miss a change committed while it waited, so it refuses another isolation with
-- SQLSTATE 55000 (object_not_in_prerequisite_state, as priority_members_recompute does).
--
-- The guards are taken in a block of their own (begin … exception), whose rollback gives back that
-- attempt's guards and keeps the function's local variables. Each attempt takes the whole set it
-- knows, in ascending order, empty at first, and then runs discovery (user_agent_unread_discovered)
-- as a statement of its own, volatile, so it reads a snapshot taken once the guards are held,
-- whether or not it waited for one: a change can commit between the transaction's statement and
-- its settle without the settle ever waiting. Where discovery names a stripe the set lacks, or
-- needs one exclusive that the set holds shared, the function takes the larger set again, after
-- the block raises its own SQLSTATE and rolls back where the attempt held any guard; it never
-- raises a stripe it holds in place. The set only grows, each stripe entering once and becoming
-- exclusive once, so it is stable within 512 expansions. Then the guards stay held to the commit.
-- It takes no row of messages under them.
create function user_agent_unread_guard(out found_logins text[], out found_sessions text[])
language plpgsql as $$
declare
  guard_class constant integer := pg_catalog.hashtext('dispatch-user-agent-unread-roots');
  held_stripes integer[] := '{}';
  held_exclusive boolean[] := '{}';
  next_stripes integer[];
  next_exclusive boolean[];
  stripe_index integer;
  holding boolean;
begin
  if pg_catalog.current_setting('transaction_isolation') <> 'read committed' then
    raise exception
      'user_agent_unread_guard settles a write of messages or user_agent_reply_read only under READ COMMITTED isolation (got %): under a fixed snapshot its discovery would miss a change committed while it waited on a guard',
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
end;
$$;

-- user_agent_unread_refresh_every_pair counts every direct pair again: the statement trigger of a
-- truncate of user_agent_read, user_agent_state or user_agent_reply_read (20261223201208 through
-- 20261223201210), which fires no row trigger and may have moved any pair's read mark, Clear or
-- read-by-id rows. It takes priority_members_lock before the first pair, as kept_values_settle does
-- before its first kept row (20261223201201).
create function user_agent_unread_refresh_every_pair() returns trigger language plpgsql as $$
declare
  v_logins text[];
  v_sessions text[];
begin
  perform public.priority_members_lock_shared();
  select coalesce(array_agg(p.login order by p.login, p.session_id), '{}'),
         coalesce(array_agg(p.session_id order by p.login, p.session_id), '{}')
    into v_logins, v_sessions
    from (
      select distinct lower(m.author->>'id') as login,
                      substr(m.target, length('session:') + 1) as session_id
        from public.messages m
       where m.issue_key is null
         and m.in_reply_to is null
         and m.target like 'session:%'
         and m.author->>'kind' = 'user'
    ) p;
  perform public.user_agent_unread_refresh(v_logins, v_sessions);
  return null;
end;
$$;

-- user_agent_unread_fill_batch is one batch of the pass's fill (store.FillUserAgentUnread): it
-- takes the next `size` distinct (login, session_id) pairs above the cursor from
-- messages_direct_roots, counts each through user_agent_unread_refresh, moves the cursor to the
-- last of them and answers how many it took. A batch that finds no pair above the cursor deletes
-- the cursor row and answers 0, and so does one that finds no row.
create function user_agent_unread_fill_batch(size integer) returns integer language plpgsql as $$
declare
  passed_login text;
  passed_session text;
  batch_logins text[];
  batch_sessions text[];
begin
  select login, session_id into passed_login, passed_session
    from public.user_agent_unread_fill
    for update;
  if not found then
    return 0;
  end if;
  select coalesce(array_agg(taken.login order by taken.login, taken.target), '{}'),
         coalesce(array_agg(substr(taken.target, length('session:') + 1) order by taken.login, taken.target), '{}')
    into batch_logins, batch_sessions
    from (
      select distinct lower(m.author->>'id') as login, m.target
        from public.messages m
       where m.issue_key is null
         and m.in_reply_to is null
         and m.target like 'session:%'
         and m.author->>'kind' = 'user'
         and (lower(m.author->>'id'), m.target) > (passed_login, 'session:' || passed_session)
       order by 1, 2
       limit size
    ) taken;
  if cardinality(batch_logins) = 0 then
    delete from public.user_agent_unread_fill;
    return 0;
  end if;
  perform public.user_agent_unread_refresh(batch_logins, batch_sessions);
  update public.user_agent_unread_fill
     set login = batch_logins[cardinality(batch_logins)],
         session_id = batch_sessions[cardinality(batch_sessions)];
  return cardinality(batch_logins);
end;
$$;
