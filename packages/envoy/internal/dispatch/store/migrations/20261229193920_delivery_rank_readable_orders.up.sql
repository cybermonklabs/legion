-- 20261229193920_delivery_rank_readable_orders.up.sql - a project's stored order counts its own issues and public ones.
--
-- An issue of a private project counts in the order of its own project alone, and a path through it reaches no other
-- project (delivery_rank_order_projects). So a delivery input of such an issue raises the revision of no other project.
--
-- Which projects count an issue changes with a switch of visibility. A delivery input therefore stages its issue, and the
-- commit finds the projects. It first locks the revision of each project that links reach whatever its visibility
-- (delivery_rank_lock_set): a switch locks the same rows, so the commit reads the visibility that stands.
--
-- A write locks the revision rows of its set in one statement, in key order (delivery_rank_lock_revisions). A link can
-- commit while a raise waits for one of them and lead to a lower key. So delivery_rank_raise_orders takes its set in a
-- subtransaction and finds the set again in a new snapshot, which READ COMMITTED gives each statement. Where the set grew,
-- the rollback gives back every row of the attempt, the inserted ones too, before the next attempt waits for the larger
-- set. Each such attempt adds a project, so the attempts end. A set that did not grow is final: a write of a link locks the
-- revision of its issue's project before it commits. The lock that writers of links share (lockDeploymentIssueDependencies
-- in api/issue_parent.go) cannot hold the set still: they take it before their owner locks, and a delivery reaches its
-- commit holding owner locks.
--
-- A fixed snapshot never shows such a link. So the search for the connected projects refuses every isolation but READ
-- COMMITTED (delivery_rank_read_committed), as issue_resolved_recompute does, whether or not another write competes. A
-- delivery input is refused before it looks for an issue that waits on it.
--
-- Two UPDATE statements of one transaction that each switch a project are two sets: the second waits while the transaction
-- holds the rows of the first. One UPDATE of both projects takes one set.
--
-- A switch between public and private raises, in its own transaction, the revision of each project that counts the switched
-- project's issues while it is public, and stages a wake for each. The publisher computes the order and announces it. A
-- project that is switched alone gets no wake: its own order counts its issues either way, and project.access_changed
-- carries its revision.
--
-- Links lead out of a switched project only at an issue that waits for one of another project or has one waiting on it. So
-- a switch starts its search at these issues (delivery_rank_border_issues), and finds them again once it holds its rows.
--
-- One UPDATE can switch several projects, and their raises are one set of locks. So the trigger fires once for a statement
-- and reads the switched projects from its transition tables. A trigger on named columns can have none, so this one fires
-- on each update of projects and leaves at once where no visibility changed.
--
-- A wake without seeds comes from a statement of the release before, which names the project itself.
--
-- The claim of the staged wakes fires on an insert. A transaction that makes that constraint immediate has already
-- raised its earlier wakes when it stages the next input. So delivery_rank_stage_inputs deletes the raised wake of the
-- project first, and the claim that follows writes it again.
--
-- The trigger functions run as their owner, since the login whose write fires them can see too few issues to find the
-- projects and has no right to raise a revision. Each has a fixed search_path and is closed to PUBLIC. The functions that
-- the server calls itself have the same path, and they and those that they call are closed to PUBLIC too. A trigger that
-- another role made on one of them would then run that role's code with the owner's rights. So the migration first takes
-- the three looks of 20261229060001_check_scope_trigger_owners, which says why each is needed and why they stand in this
-- order, and refuses beside what it finds.
--
-- The new column takes ACCESS EXCLUSIVE on delivery_rank_order_wakes for the catalog write. Only the publisher and the
-- staging writes, all short, hold that table. `create or replace trigger` takes SHARE ROW EXCLUSIVE on projects, which
-- blocks the writers of projects for the catalog write and no reader. The rest changes functions alone.
set local lock_timeout = '500ms';

do $bindings$
declare
  open_rights text;
  unfinished text;
  foreign_triggers text;
begin
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('this migration needs read committed: under %s it would miss a trigger that is committed while it runs',
        current_setting('transaction_isolation'));
  end if;

  select string_agg(format('%s may execute public.%I()',
           case held.grantee when 0 then 'PUBLIC' else held.grantee::regrole::text end, p.proname),
           '; ' order by p.proname, held.grantee)
    into open_rights
    from pg_catalog.pg_proc p
    cross join lateral pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
   where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype
     and held.privilege_type = 'EXECUTE' and held.grantee <> p.proowner
     and (held.grantee <> 0 or p.proname in (
       'delivery_rank_commit_inputs', 'delivery_rank_queue_inputs', 'delivery_rank_visibility_revision'));
  if open_rights is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a role that may execute a trigger function can make a trigger that runs the role''s own code as %I: %s; revoke each such right, then migrate again',
        current_user, open_rights);
  end if;

  select string_agg(format('%s holds a lock on table %s',
           case when session.pid is not null then format('process %s of %s', session.pid, quote_ident(session.usename))
             when prepared.gid is not null then format('the prepared transaction %L of %s', prepared.gid, quote_ident(prepared.owner))
             else 'an unknown transaction' end,
           held.relation::regclass), '; ' order by held.pid, held.virtualtransaction, held.relation)
    into unfinished
    from pg_catalog.pg_locks held
    left join pg_catalog.pg_class locked on locked.oid = held.relation
    left join pg_catalog.pg_stat_activity session on session.pid = held.pid
    left join lateral (
      select p.gid, p.owner from pg_catalog.pg_prepared_xacts p
        join pg_catalog.pg_locks own on own.locktype = 'transactionid' and own.transactionid = p.transaction
       where held.pid is null and own.virtualtransaction = held.virtualtransaction) prepared on true
   where held.locktype = 'relation' and held.mode = 'ShareRowExclusiveLock' and held.granted
     and held.database = (select oid from pg_catalog.pg_database where datname = current_database())
     and held.pid is distinct from pg_backend_pid()
     and pg_catalog.pg_get_userbyid(locked.relowner) is distinct from current_user;
  if unfinished is not null then
    raise exception using errcode = 'lock_not_available',
      message = format('an open transaction can have made a trigger that would run its owner''s code as %I: %s; if one does not end by itself, end its session or roll the prepared transaction back, then migrate again',
        current_user, unfinished);
  end if;

  select string_agg(format('%I on %I.%I, which %I owns, runs public.%I()',
           t.tgname, n.nspname, c.relname, pg_catalog.pg_get_userbyid(c.relowner), p.proname),
           '; ' order by n.nspname, c.relname, t.tgname)
    into foreign_triggers
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_namespace n on n.oid = c.relnamespace
    join pg_catalog.pg_proc p on p.oid = t.tgfoid
   where p.pronamespace = 'public'::regnamespace and pg_catalog.pg_get_userbyid(c.relowner) <> current_user;
  if foreign_triggers is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a trigger on a table that %I does not own could run its owner''s code as %I: %s; remove each such trigger, then migrate again',
        current_user, current_user, foreign_triggers);
  end if;
end
$bindings$;

alter table public.delivery_rank_order_wakes add column seeds text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (seeds) on public.delivery_rank_order_wakes to dispatch_reader;
  end if;
end
$$;

create function public.delivery_rank_read_committed(p_function text) returns void language plpgsql stable as $$
declare
  v_isolation text := pg_catalog.current_setting('transaction_isolation');
begin
  if v_isolation <> 'read committed' then
    raise exception
      '% requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss a link that another write committed while it waited on a delivery-rank revision',
      p_function, v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;
end $$;
revoke execute on function public.delivery_rank_read_committed(text) from public;

create function public.delivery_rank_order_projects(seeds text[], shown text[]) returns setof text language sql stable as $$
  with recursive hidden(keys) as (
    select array(select key from projects where visibility = 'private' and key <> all(shown))
  ), seeded(key, project_key, private_key) as materialized (
    select i.key, i.project_key, case when i.project_key = any(h.keys) then i.project_key end
    from issues i, hidden h
    where i.key = any(seeds)
  ), reached(key, project_key, private_key) as (
    select s.key, s.project_key, s.private_key
    from seeded s
    where exists (select from issue_links l where l.issue_key = s.key and l.kind = 'blocked_by')
    union
    select i.key, i.project_key, case when i.project_key = any(h.keys) then i.project_key else r.private_key end
    from reached r
    join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
    join issues i on i.key = l.target_key, hidden h
    where r.private_key is null or i.project_key = r.private_key or i.project_key <> all(h.keys)
  )
  select project_key from seeded
  union
  select project_key from reached where private_key is null or private_key = project_key
  union
  select i.project_key
  from seeded s
  join issue_links l on l.target_key = s.key and l.kind = 'blocked_by'
  join issues i on i.key = l.issue_key
  where s.private_key is null or s.private_key = i.project_key
$$;
revoke execute on function public.delivery_rank_order_projects(text[], text[]) from public;

create function public.delivery_rank_linked_projects(seeds text[]) returns setof text
language plpgsql stable
set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform delivery_rank_read_committed('delivery_rank_linked_projects');
  return query select * from delivery_rank_order_projects(seeds, array(select key from projects where visibility = 'private'));
end $$;
revoke execute on function public.delivery_rank_linked_projects(text[]) from public;

create or replace function public.delivery_rank_order_projects(seeds text[]) returns setof text
language plpgsql stable
set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform delivery_rank_read_committed('delivery_rank_order_projects');
  return query select * from delivery_rank_order_projects(seeds, '{}'::text[]);
end $$;
revoke execute on function public.delivery_rank_order_projects(text[]) from public;

create function public.delivery_rank_lock_set(named text[], changed text[]) returns text[] language sql stable as $$
  select array(select unnest(named) union select p from delivery_rank_linked_projects(changed) p order by 1)
$$;
revoke execute on function public.delivery_rank_lock_set(text[], text[]) from public;

create function public.delivery_rank_lock_revisions(projects text[]) returns void
language sql
set search_path = pg_catalog, public, pg_temp
as $$
  insert into delivery_rank_project_revisions as stored (project_key, revision)
    select p, 0 from unnest(projects) p order by p
    on conflict (project_key) do update set revision = stored.revision where false
$$;
revoke execute on function public.delivery_rank_lock_revisions(text[]) from public;

create function public.delivery_rank_border_issues(switched text[]) returns text[] language sql stable as $$
  select array(
    select i.key
    from issues i
    join issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
    join issues other on other.key = l.target_key and other.project_key <> i.project_key
    where i.project_key = any(switched)
    union
    select i.key
    from issues i
    join issue_links l on l.target_key = i.key and l.kind = 'blocked_by'
    join issues other on other.key = l.issue_key and other.project_key <> i.project_key
    where i.project_key = any(switched)
  )
$$;
revoke execute on function public.delivery_rank_border_issues(text[]) from public;

create function public.delivery_rank_raise_orders(named text[], changed text[], switched text[]) returns setof text
language plpgsql as $$
declare
  seeds text[] := changed || delivery_rank_border_issues(switched);
  linked text[] := delivery_rank_lock_set(named || switched, seeds);
  reached text[];
  owner_key text;
begin
  loop
    begin
      perform delivery_rank_lock_revisions(linked);
      seeds := changed || delivery_rank_border_issues(switched);
      reached := delivery_rank_lock_set(linked, seeds);
      exit when reached <@ linked;
      raise sqlstate 'RO001';
    exception when sqlstate 'RO001' then
      linked := reached;
    end;
  end loop;
  for owner_key in
    select unnest(named || switched) union select p from delivery_rank_order_projects(seeds, switched) p order by 1
  loop
    perform delivery_rank_advance_project(owner_key);
    return next owner_key;
  end loop;
end $$;
revoke execute on function public.delivery_rank_raise_orders(text[], text[], text[]) from public;

create function public.delivery_rank_stage_inputs(changed text[]) returns void
language sql
set search_path = pg_catalog, public, pg_temp
as $$
  delete from delivery_rank_order_wakes w using issues i
    where w.writer = txid_current() and w.advanced and i.key = any(changed) and w.project_key = i.project_key;
  insert into delivery_rank_order_wakes as staged (project_key, seeds)
    select project_key, array_agg(key order by key) from issues where key = any(changed) group by project_key order by project_key
    on conflict (writer, project_key) do update
      set seeds = coalesce(staged.seeds, '{}') || excluded.seeds
      where staged.seeds is null or not staged.seeds @> excluded.seeds
$$;
revoke execute on function public.delivery_rank_stage_inputs(text[]) from public;

create or replace function public.delivery_rank_queue_inputs() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  seeds text[];
begin
  if not issue_planned_blocker_delivery_enabled() then
    return null;
  end if;
  if tg_table_name = 'merge_window_repositories' then
    if (old.repo, old.default_branch) is not distinct from (new.repo, new.default_branch) then
      return null;
    end if;
    select array_agg(distinct h.issue_key) into seeds from pull_request_heads h
      where lower(h.repo) in (old.repo, new.repo) and h.state = 'merged' and h.issue_key is not null;
  elsif tg_table_name = 'events' then
    seeds := array[new.issue_key];
  else
    if tg_table_name = 'workflow_task_slots' then
      if (old.issue_key, old.task_key, old.task_id, old.merges, old.cancelled, old.attempt, old.result_attempt)
         is not distinct from
         (new.issue_key, new.task_key, new.task_id, new.merges, new.cancelled, new.attempt, new.result_attempt) then
        return null;
      end if;
    elsif tg_table_name = 'pull_request_heads' then
      if (old.issue_key, old.repo, old.number, old.head_sha, old.state, old.base_ref, old.merge_commit_sha, old.attribution_complete)
         is not distinct from
         (new.issue_key, new.repo, new.number, new.head_sha, new.state, new.base_ref, new.merge_commit_sha, new.attribution_complete) then
        return null;
      end if;
    elsif tg_table_name = 'workflow_task_pull_requests' then
      if (old.issue_key, old.task_key, old.repo, old.number) is not distinct from (new.issue_key, new.task_key, new.repo, new.number) then
        return null;
      end if;
    end if;
    seeds := array[old.issue_key, new.issue_key];
  end if;
  perform delivery_rank_read_committed('delivery_rank_queue_inputs');
  if exists (select from issue_links where kind = 'blocked_by' and target_key = any(seeds)) then
    perform delivery_rank_stage_inputs(seeds);
  end if;
  return null;
end $$;
revoke execute on function public.delivery_rank_queue_inputs() from public;

create or replace function public.delivery_rank_commit_inputs() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  named text[];
  changed text[];
begin
  with claimed as (
    delete from delivery_rank_order_wakes where writer = new.writer and not advanced returning project_key, seeds
  )
  select array(select project_key from claimed where seeds is null), array(select distinct unnest(seeds) from claimed)
    into named, changed;
  if named = '{}' and changed = '{}' then
    return null;
  end if;
  insert into delivery_rank_order_wakes (writer, project_key, advanced)
    select new.writer, raised, true from delivery_rank_raise_orders(named, changed, '{}') raised
    on conflict (writer, project_key) do update set advanced = true;
  perform pg_notify('dispatch_rank_orders', '');
  return null;
end $$;
revoke execute on function public.delivery_rank_commit_inputs() from public;

create or replace function public.delivery_rank_visibility_revision() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  switched text[];
begin
  select array_agg(n.key order by n.key) into switched
    from new_rows n join old_rows o on o.key = n.key
    where n.visibility is distinct from o.visibility;
  if switched is null then
    return null;
  end if;
  insert into delivery_rank_order_wakes (project_key, advanced)
    select raised, true
    from delivery_rank_raise_orders('{}', '{}', switched) raised
    where cardinality(switched) > 1 or raised <> switched[1]
    on conflict do nothing;
  perform pg_notify('dispatch_rank_orders', '');
  return null;
end $$;
revoke execute on function public.delivery_rank_visibility_revision() from public;
create or replace trigger delivery_rank_visibility_revision after update on public.projects
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.delivery_rank_visibility_revision();
