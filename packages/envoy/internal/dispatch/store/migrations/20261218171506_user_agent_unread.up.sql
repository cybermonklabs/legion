-- 20261218171506_user_agent_unread.up.sql
--
-- Each person's kept count of each session's unread direct replies (dispatch://INFRA-7293):
-- user_agent_unread holds one row for each (canonical login, session_id) whose unread reply count
-- under unreadDirectRepliesCTE (internal/dispatch/api/unread_replies.go) is above zero, so
-- GET /api/v1/me/agents/state and GET /api/v2/me/marks read it by primary key where they used to
-- walk every direct thread and every reply under it on each request.
--
-- The table is kept by triggers on messages, user_agent_read, user_agent_state and
-- user_agent_reply_read (20261218171507 through 20261218171510), each in a migration of its own,
-- and by the boot's fill (store.FillUserAgentUnread) for what was stored before them. Each write
-- those triggers watch fires two, as 20261218171501's do: an immediate one owes the pairs its row
-- can move a count (user_agent_unread_owe), and a constraint trigger deferred to the commit
-- settles them (kept_values_settle). Every writer counts through user_agent_unread_refresh under
-- the pair's row lock, so concurrent writers of one pair never lose a change.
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
-- boot after the fill has finished reads one empty table and stops. Inserted here whatever
-- messages holds, as 20261218171501's cursor is.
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

-- user_agent_unread_root_pair climbs in_reply_to from start_id to its root, however deep, and
-- answers the (canonical login, session_id) pair when the root is a person's direct message to a
-- session, or no row otherwise. A climb that runs into a cycle of in_reply_to reaches no root and
-- answers no row, as the walk down from the roots (user_agent_unread_count) never reaches such a
-- reply either. It finds the cycle without remembering every id it passed: it keeps one id, and
-- moves it up to where the climb stands each time the steps since the last move reach a power of
-- two (Brent's cycle detection), so it takes fewer than three steps for each message it reaches.
create function user_agent_unread_root_pair(start_id uuid)
returns table(login text, session_id text) language plpgsql stable as $$
declare
  v_id uuid := start_id;
  v_parent uuid;
  v_issue text;
  v_target text;
  v_author jsonb;
  v_mark uuid;
  v_steps integer := 0;
  v_reach integer := 1;
begin
  while v_id is not null loop
    select in_reply_to, issue_key, target, author
      into v_parent, v_issue, v_target, v_author
      from public.messages
     where id = v_id;
    if not found then
      return;
    end if;
    if v_parent is null then
      if v_issue is null and v_target like 'session:%' and v_author->>'kind' = 'user' then
        login := lower(v_author->>'id');
        session_id := substr(v_target, length('session:') + 1);
        return next;
      end if;
      return;
    end if;
    if v_parent = v_mark then
      return;
    end if;
    v_id := v_parent;
    v_steps := v_steps + 1;
    if v_steps = v_reach then
      v_mark := v_id;
      v_steps := 0;
      v_reach := v_reach * 2;
    end if;
  end loop;
  return;
end;
$$;

-- user_agent_unread_pair_of answers the (canonical login, session_id) pair a message counts for:
-- the message's own pair when it is a root, a person's direct message to a session (the test
-- user_agent_unread_root_pair applies to the root it finds), and the pair of its root when it is
-- a reply (user_agent_unread_root_pair), or no row otherwise. The triggers on messages call it
-- for the row before and the row after a change.
create function user_agent_unread_pair_of(in_reply_to uuid, issue_key text, target text, author jsonb)
returns table(login text, session_id text) language sql stable as $$
  select lower($4->>'id'), substr($3, length('session:') + 1)
   where $1 is null and $2 is null and $3 like 'session:%' and $4->>'kind' = 'user'
  union all
  select pair.login, pair.session_id
    from public.user_agent_unread_root_pair($1) pair
   where $1 is not null
$$;

-- user_agent_unread_refresh counts each named (login, session_id) pair again under the pair's row
-- lock and keeps a row only where the count is above zero. The lock loop is agent_activity_refresh's
-- (20261218171501): take an existing row `for update`, or insert a row of 1 and take it, then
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
-- 20261218171501) that the pair (of_login, of_session) is owed a count, which kept_values_settle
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

-- user_agent_unread_refresh_every_pair counts every direct pair again: the statement trigger of a
-- truncate of user_agent_read, user_agent_state or user_agent_reply_read (20261218171508 through
-- 20261218171510), which fires no row trigger and may have moved any pair's read mark, Clear or
-- read-by-id rows. It takes priority_members_lock before the first pair, as kept_values_settle does
-- before its first kept row (20261218171501).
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

-- user_agent_unread_fill_batch is one batch of the boot's fill (store.FillUserAgentUnread): it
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
