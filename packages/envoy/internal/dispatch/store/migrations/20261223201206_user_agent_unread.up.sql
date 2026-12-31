-- Every source writer must maintain unread counts in its own transaction.
-- Counts need a fresh snapshot after the ancestry guards and the pair's row lock.
create table public.user_agent_unread (
  login text not null,
  session_id text not null,
  -- One person's replies from one session fit the API's integer count.
  -- squawk-ignore prefer-bigint-over-int
  unread integer not null check (unread > 0),
  primary key (login, session_id)
);

create table public.user_agent_unread_fill (
  singleton boolean primary key default true check (singleton),
  login text not null default '',
  session_id text not null default ''
);
insert into public.user_agent_unread_fill default values;

-- The target prefix predicate lets PostgreSQL use messages_direct_roots.
-- Clear rows must use canonical logins, as the live reader's actor identities do.
create function public.user_agent_unread_count(of_login text, of_session text) returns integer language sql stable as $$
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
revoke execute on function public.user_agent_unread_count(text, text) from public;

-- A changed message's first old parent preserves the chain concurrent writers can still see.
-- An inserted message has no old chain.
create function public.user_agent_unread_link(of_node uuid, old_view boolean, out link_parent uuid, out link_ends boolean)
language plpgsql stable set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.user_agent_unread_link(uuid, boolean) from public;

-- All climbs entering one cycle need the same representative, including after an ancestry change.
-- Brent's cycle detection bounds memory independently of the chain's depth.
create function public.user_agent_unread_root_of(start_id uuid, old_view boolean) returns uuid language plpgsql stable
  set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.user_agent_unread_root_of(uuid, boolean) from public;

create function public.user_agent_unread_direct_pair(of_root uuid, out pair_login text, out pair_session text)
language plpgsql stable set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.user_agent_unread_direct_pair(uuid) from public;

create function public.user_agent_unread_pair_of(in_reply_to uuid, issue_key text, target text, author jsonb)
returns table(login text, session_id text) language sql stable as $$
  select lower($4->>'id'), substr($3, length('session:') + 1)
   where $1 is null and $2 is null and $3 like 'session:%' and $4->>'kind' = 'user'
  union all
  select pair.pair_login, pair.pair_session
    from public.user_agent_unread_direct_pair(public.user_agent_unread_root_of($1, false)) pair
   where $1 is not null and pair.pair_login is not null
$$;
revoke execute on function public.user_agent_unread_pair_of(uuid, text, text, jsonb) from public;

-- The count needs its own statement snapshot after the pair's row is held.
-- Retrying handles another writer inserting or deleting that row during either lock attempt.
create function public.user_agent_unread_refresh(logins text[], sessions text[]) returns void language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.user_agent_unread_refresh(text[], text[]) from public;

create function public.user_agent_unread_owe(of_login text, of_session text) returns void language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if of_login is null or of_session is null then
    return;
  end if;
  perform public.kept_values_owed_ready();
  insert into pg_temp.user_agent_unread_owed (login, session_id) values (of_login, of_session)
    on conflict (login, session_id) do nothing;
end;
$$;
revoke execute on function public.user_agent_unread_owe(text, text) from public;

create function public.user_agent_unread_owe_seed(of_seed uuid, of_reader text, of_exclusive boolean, of_old_view boolean)
returns void language plpgsql set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.user_agent_unread_owe_seed(uuid, text, boolean, boolean) from public;

-- Fixed stripes bound advisory-lock usage when a write affects thousands of roots.
create function public.user_agent_unread_stripe(of_id uuid) returns integer language sql immutable as $$
  select (pg_catalog.hashtextextended($1::text, 0) & 255)::integer
$$;
revoke execute on function public.user_agent_unread_stripe(uuid) from public;

-- Shared climbs must visit each source link once, rather than once for every seed on the chain.
create function public.user_agent_unread_roots(old_view boolean) returns table(start_id uuid, root_id uuid)
language plpgsql stable set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.user_agent_unread_roots(boolean) from public;

-- An absent id needs its own guard so a concurrent publication cannot escape a read-by-id mark.
-- Each volatile call needs a fresh snapshot after the guards already acquired.
create function public.user_agent_unread_discovered()
returns table(guard_stripe integer, guard_exclusive boolean, owed_login text, owed_session text)
language plpgsql volatile set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.user_agent_unread_discovered() from public;

-- Discovery must repeat after guards are held, even when no lock acquisition waited.
-- Expanding a guard set rolls back that attempt to preserve ascending stripe order.
-- A later settlement in the same transaction can still upgrade an earlier shared guard in place.
create function public.user_agent_unread_guard(out found_logins text[], out found_sessions text[])
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  guard_class constant integer := pg_catalog.hashtext('dispatch-user-agent-unread-roots');
  held_stripes integer[] := '{}';
  held_exclusive boolean[] := '{}';
  next_stripes integer[];
  next_exclusive boolean[];
  stripe_index integer;
  holding boolean;
begin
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
revoke execute on function public.user_agent_unread_guard() from public;

create function public.user_agent_unread_refresh_every_pair() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
declare
  v_logins text[];
  v_sessions text[];
begin
  perform public.priority_members_trigger_lock('user_agent_unread_refresh_every_pair', false);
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
revoke execute on function public.user_agent_unread_refresh_every_pair() from public;

-- Existing kept keys must also be visited so a rebuild removes counts whose source roots are gone.
-- Limit each indexed input before merging, so the batch holds at most size pairs.
create function public.user_agent_unread_fill_batch(size integer) returns integer language plpgsql
  set search_path = pg_catalog, public, pg_temp as $$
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
  select coalesce(array_agg(taken.login order by taken.login, taken.session_id), '{}'),
         coalesce(array_agg(taken.session_id order by taken.login, taken.session_id), '{}')
    into batch_logins, batch_sessions
    from (
      select listed.login, listed.session_id
        from (
          select roots.login, substr(roots.target, length('session:') + 1) as session_id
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
            ) roots
          union
          (select unread.login, unread.session_id
             from public.user_agent_unread unread
            where (unread.login, unread.session_id) > (passed_login, passed_session)
            order by unread.login, unread.session_id
            limit size)
        ) listed
       order by listed.login, listed.session_id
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
revoke execute on function public.user_agent_unread_fill_batch(integer) from public;
