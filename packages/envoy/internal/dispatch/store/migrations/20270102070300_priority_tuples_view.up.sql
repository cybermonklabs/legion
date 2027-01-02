-- 20270102070300_priority_tuples_view.up.sql — priority_tuples becomes a view of graph_tuples.
--
-- The same as 20270102070200_priority_nodes_view, for the facts of the priorities and the links of the
-- issues that advance one. The numbers of these facts in graph_tuples are their old ones and 10^12.
--
-- The triggers that kept priority_members go with the table. The two that wait on graph_tuples
-- (20270101054700_graph_tuples_work_record_triggers) take over here: a new body of their functions locks
-- no table. The functions that read both tables of the priorities read the graph from here on.
-- events_controller_feed compares xmin, which a view does not have.
set local lock_timeout = '500ms';
lock table public.priority_tuples in access exclusive mode;

do $$ begin
  if exists (select from public.priority_tuples) and not exists (
      select from public.table_copies where copy = 'graph_stores' and proved_at is not null) then
    raise exception 'priority_tuples holds rows that the graph is not proved to hold'
      using hint = 'First run a release that has 20270101055100_graph_store_copy and not this migration, until its job has stored proved_at in table_copies.';
  end if;
end $$;

insert into public.key_fills (table_name, done_at) values ('priority_tuples', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);

-- legion-envoy-v103.0.0 reads and writes priority_tuples, and the view of this name keeps both.
-- squawk-ignore ban-drop-table
drop table public.priority_tuples;
create view priority_tuples with (security_invoker = true) as
  select seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted, project_key, owner, parties,
    target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties
  from graph_tuples where from_kind = 'priority' or from_kind = 'issue' and kind = 'advances' and to_kind = 'priority';
alter view priority_tuples alter column asserted set default true;
do $$ begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted, project_key, owner, parties,
    target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on priority_tuples to dispatch_reader;
  end if;
end $$;

CREATE OR REPLACE FUNCTION public.graph_priority_members_recompute()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  perform public.priority_members_recompute(array[new.from_id], new.to_id, true);
  return null;
end $function$;

CREATE OR REPLACE FUNCTION public.graph_priority_members_exclusive()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  perform pg_catalog.set_config('dispatch.priority_members_exclusive', 'on', true);
  return null;
end $function$;

CREATE OR REPLACE FUNCTION public.priority_members_recompute(p_root_keys text[], p_priority_id text DEFAULT NULL::text, p_include_descendants boolean DEFAULT true)
 RETURNS void
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  v_targets text[];
begin
  -- Serialize all writers of priority_members (triggers and fill batches) before any read so each
  -- recompute reads a state strictly after every writer that held this lock before it.
  perform public.priority_members_trigger_lock('priority_members_recompute', true);

  if p_root_keys is null or cardinality(p_root_keys) = 0 then
    return;
  end if;

  if p_include_descendants then
    with recursive subtree_walk (key, depth, path, is_cycle) as (
      select i.key, 0, array[i.key], false
      from public.issues i
      where i.key = any(p_root_keys)
      union all
      select c.key, s.depth + 1, s.path || c.key, c.key = any(s.path)
      from subtree_walk s
      join public.issues c on c.parent_key = s.key
      where not s.is_cycle and s.depth < 32
    )
    select array_agg(distinct key) into v_targets from subtree_walk;
  else
    select array_agg(i.key) into v_targets
    from public.issues i
    where i.key = any(p_root_keys);
  end if;

  if v_targets is null or cardinality(v_targets) = 0 then
    return;
  end if;

  if p_priority_id is not null then
    delete from public.priority_members
    where priority_id = p_priority_id
      and issue_key = any(v_targets);
  else
    delete from public.priority_members
    where issue_key = any(v_targets);
  end if;

  -- Climb at most 32 links along issues.parent_key from every target issue. Because each issue has
  -- at most one parent_key, every target produces at most 33 rows even in the presence of a cycle,
  -- and matches the walk's 32-link depth bound (depth 0 = own, depth 1..32 = inherited).
  with recursive above (issue_key, ancestor_key, depth) as (
    select t.key, t.key, 0
    from unnest(v_targets) as t(key)
    union all
    select a.issue_key, i.parent_key, a.depth + 1
    from above a
    join public.issues i on i.key = a.ancestor_key
    where i.parent_key is not null and a.depth < 32
  ),
  ancestors as materialized (
    select distinct ancestor_key from above
  ),
  seeds as materialized (
    select newest.from_id as issue_key, newest.to_id as priority_id
    from ancestors anc
    cross join lateral (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'issue'
        and t.kind = 'advances'
        and t.to_kind = 'priority'
        and t.from_id = anc.ancestor_key
        and (p_priority_id is null or t.to_id = p_priority_id)
      order by t.from_id, t.to_id, t.seq desc
    ) newest
    where newest.asserted
  )
  insert into public.priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
                                       last_seq, last_event_at, last_event_at_seq, rank, created_at)
  select s.priority_id,
         a.issue_key,
         bool_or(a.depth = 0) as own,
         bool_or(a.depth > 0) as inherited,
         i.project_key,
         i.status,
         i.closed_at,
         i.claimed_by is not null as claimed,
         i.last_seq,
         i.last_event_at,
         i.last_event_at_seq,
         i.rank,
         i.created_at
  from above a
  join seeds s on s.issue_key = a.ancestor_key
  join public.issues i on i.key = a.issue_key
  group by s.priority_id, a.issue_key, i.key;
end $function$;

CREATE OR REPLACE FUNCTION public.dispatch_issue_inherited_values(subjects text[], at_cut timestamp with time zone DEFAULT NULL::timestamp with time zone)
 RETURNS TABLE(issue_key text, priority smallint, priority_source text, ids text[], revision bigint, inherited text[], origins text[])
 LANGUAGE plpgsql
 STABLE PARALLEL SAFE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  if at_cut is null then
    return query
    with settings as materialized (
      select (select public.dispatch_request_role()) as request,
             (select public.dispatch_viewer_projects()) as projects
    ), visible as materialized (
      select i.key
      from public.issues i cross join settings s
      where i.key = any(subjects) and (not s.request or i.project_key = any(s.projects))
    ), chain as materialized (
      select c.*
      from public.dispatch_issue_inheritance(array(select v.key from visible v), null) c
    ), resolved as (
      select distinct on (c.start) c.start, c.key, c.project_key, c.priority as prio, c.depth
      from chain c
      where c.priority is not null
      order by c.start, c.depth
    ), current_advances as materialized (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.seq, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
        and t.from_id in (select c.key from chain c)
      order by t.from_id, t.to_id, t.seq desc
    ), live as materialized (
      select n.id collate "C" as id
      from public.graph_nodes n
      where n.kind = 'priority' and n.state = 'live'
    ), advances as (
      select c.start,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth = 0), '{}') as own_ids,
             coalesce(max(a.seq) filter (where c.depth = 0), 0) as own_revision,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth > 0), '{}') as inh_ids
      from chain c
      left join current_advances a on a.from_id = c.key
      left join live l on l.id = a.to_id collate "C"
      group by c.start
    )
    select v.key, r.prio,
           case when r.depth > 0 and (not s.request or r.project_key = any(s.projects)) then r.key end,
           a.own_ids, a.own_revision, a.inh_ids,
           array(select u.id from unnest(a.own_ids) as u(id) where not (u.id = any(a.inh_ids)) order by u.id collate "C")
    from visible v
    cross join settings s
    join advances a on a.start = v.key
    left join resolved r on r.start = v.key;
  else
    return query
    with settings as materialized (
      select (select public.dispatch_request_role()) as request,
             (select public.dispatch_viewer_projects()) as projects
    ), visible as materialized (
      select i.key
      from public.issues i cross join settings s
      where i.key = any(subjects) and (not s.request or i.project_key = any(s.projects))
    ), chain as materialized (
      select c.*
      from public.dispatch_issue_inheritance(array(select v.key from visible v), at_cut) c
    ), resolved as (
      select distinct on (c.start) c.start, c.key, c.project_key, c.priority as prio, c.depth
      from chain c
      where c.priority is not null
      order by c.start, c.depth
    ), current_advances as materialized (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.seq, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
        and t.from_id in (select c.key from chain c)
        and t.at <= at_cut
      order by t.from_id, t.to_id, t.seq desc
    ), live as materialized (
      select stated.id collate "C" as id
      from (
        select distinct on (t.from_id) t.from_id as id, t.to_id as state
        from public.graph_tuples t
        where t.from_kind = 'priority' and t.kind = 'state'
          and t.to_kind = 'value' and t.at <= at_cut
        order by t.from_id, t.seq desc
      ) stated
      where stated.state = 'live'
    ), advances as (
      select c.start,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth = 0), '{}') as own_ids,
             coalesce(max(a.seq) filter (where c.depth = 0), 0) as own_revision,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth > 0), '{}') as inh_ids
      from chain c
      left join current_advances a on a.from_id = c.key
      left join live l on l.id = a.to_id collate "C"
      group by c.start
    )
    select v.key, r.prio,
           case when r.depth > 0 and (not s.request or r.project_key = any(s.projects)) then r.key end,
           a.own_ids, a.own_revision, a.inh_ids,
           array(select u.id from unnest(a.own_ids) as u(id) where not (u.id = any(a.inh_ids)) order by u.id collate "C")
    from visible v
    cross join settings s
    join advances a on a.start = v.key
    left join resolved r on r.start = v.key;
  end if;
end;
$function$;

CREATE OR REPLACE FUNCTION public.events_controller_feed()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  changed jsonb := case when jsonb_typeof(new.payload->'changed') = 'array' then new.payload->'changed' else '[]'::jsonb end;
  issue_change boolean := new.type in ('issue.updated', 'issue.closed');
  members_change boolean := new.type in ('issue.updated', 'issue.closed') and changed ? 'advances';
  source_project text := case when new.type <> 'priority.updated' then new.payload->>'project' end;
  this_xact xid := pg_current_xact_id()::xid;
  most_named constant integer := 20;
  feed record;
begin
  if not exists (
    select 1 from public.project_controllers c
    where c.publication_revision is not null
      and (c.project_key = new.payload->>'project'
        or new.type = 'priority.updated'
        or (new.type in ('issue.updated', 'issue.closed') and changed ?| array['resolved_priority', 'advances']))
  ) then
    return null;
  end if;

  if new.type = 'issue.created' or (new.type = 'issue.closed'
      and not (changed ?| array['priority', 'resolved_priority', 'advances'])) then
    perform public.append_controller_feed(source_project, new.id, new.type, new.actor,
      jsonb_build_array(jsonb_build_object(
        'kind', case new.type when 'issue.created' then 'created' else 'closed' end,
        'issue', new.issue_key, 'title', coalesce(new.payload->>'title', ''))),
      case new.type when 'issue.created' then 'Created ' else 'Closed ' end
        || new.issue_key || ': ' || coalesce(new.payload->>'title', ''));
    return null;
  end if;

  for feed in
    with recursive level_below (key, project_key, status, depth) as (
      select c.key, c.project_key, c.status, 1
      from public.issues c
      where issue_change and changed ? 'resolved_priority' and c.parent_key = new.issue_key and c.priority is null
      union all
      select c.key, c.project_key, c.status, b.depth + 1
      from level_below b join public.issues c on c.parent_key = b.key
      where c.priority is null and b.depth < 32
    ), member_below (key, project_key, status, depth, path) as (
      select c.key, c.project_key, c.status, 1, array[c.key]
      from public.issues c
      where members_change and c.parent_key = new.issue_key
      union all
      select c.key, c.project_key, c.status, b.depth + 1, b.path || c.key
      from member_below b join public.issues c on c.parent_key = b.key
      where b.depth < 32
    ), old_parent (key) as (
      -- A move's event is the first to name the new parent, so the event before it names the old.
      select e.payload->>'parent'
      from public.events e
      where members_change and changed ? 'parent' and e.issue_key = new.issue_key and e.seq < new.seq
        and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.payload ? 'parent'
      order by e.seq desc
      limit 1
    ), above (era, key, depth) as (
      select s.era, s.parent, 1
      from public.issues i
      cross join lateral (
        select 'after', i.parent_key
        union all
        select 'before', case when changed ? 'parent' then (select o.key from old_parent o) else i.parent_key end
      ) s (era, parent)
      where members_change and i.key = new.issue_key and s.parent is not null
      union all
      select a.era, i.parent_key, a.depth + 1
      from above a join public.issues i on i.key = a.key
      where i.parent_key is not null and a.depth < 32
    ), concerned (key) as (
      select new.issue_key where members_change
      union
      select a.key from above a
      union
      select b.key from member_below b
    ), facts (key, id, now, before) as (
      select f.from_id, f.to_id, f.asserted,
        coalesce((
          select p.asserted from public.graph_tuples p
          where p.from_kind = 'issue' and p.from_id = f.from_id and p.kind = 'advances' and p.to_kind = 'priority'
            and p.to_id = f.to_id and p.xmin <> this_xact
          order by p.seq desc
          limit 1), false)
      from (
        select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
        from concerned c
        join public.graph_tuples t on t.from_kind = 'issue' and t.from_id = c.key and t.kind = 'advances' and t.to_kind = 'priority'
        order by t.from_id, t.to_id, t.seq desc
      ) f
    ), shifted (id) as (
      -- The priorities the issue serves, by its own facts or through its parents, that the write
      -- turned: each issue below turns with it unless it or an issue between them serves it too.
      select d.id
      from (
        select distinct x.id
        from facts x join public.graph_nodes n on n.kind = 'priority' and n.id = x.id and n.state = 'live'
        where x.key = new.issue_key or x.key in (select a.key from above a)
      ) d
      cross join lateral (
        select
          exists (select 1 from facts x where x.key = new.issue_key and x.id = d.id and x.now)
            or exists (select 1 from above a join facts x on x.key = a.key and x.id = d.id where a.era = 'after' and x.now),
          exists (select 1 from facts x where x.key = new.issue_key and x.id = d.id and x.before)
            or exists (select 1 from above a join facts x on x.key = a.key and x.id = d.id where a.era = 'before' and x.before)
      ) s (now, before)
      where s.now <> s.before
    ), member_moved (key, project_key) as (
      select b.key, b.project_key
      from member_below b cross join shifted s
      where b.status <> 'done' and b.project_key is distinct from source_project
        and not exists (select 1 from facts x where x.key = any(b.path) and x.id = s.id and x.now)
    ), level (name) as (
      select coalesce('P' || (new.payload->>'resolved_priority'), 'none')
    ), own_level (ord, field, name, line) as (
      select 1, 'priority', coalesce('P' || (new.payload->>'priority'), 'none'),
        coalesce('The own priority of ' || new.issue_key || ' is now P' || (new.payload->>'priority'),
          new.issue_key || ' no longer has a priority of its own')
      where issue_change and changed ? 'priority'
      union all
      select 2, 'resolved_priority', level.name, 'The priority of ' || new.issue_key || ' is now ' || level.name
      from level
      where issue_change and changed ? 'resolved_priority'
        and not (changed ? 'priority' and new.payload->'priority' is not distinct from new.payload->'resolved_priority')
    ), changed_priority (id) as (
      select new.payload->>'id'
      where new.type = 'priority.updated' and (new.payload->>'change' = 'deleted'
        or new.payload->>'change' = 'updated' and exists (
          select 1
          from (
            select distinct on (t.kind) t.kind, t.to_id
            from public.graph_tuples t
            where t.from_kind = 'priority' and t.from_id = new.payload->>'id' and t.kind in ('title', 'rank')
              and t.to_kind = 'value' and t.xmin = this_xact
            order by t.kind, t.seq desc
          ) written
          where written.to_id is distinct from (
            select p.to_id from public.graph_tuples p
            where p.from_kind = 'priority' and p.from_id = new.payload->>'id' and p.kind = written.kind
              and p.to_kind = 'value' and p.xmin <> this_xact
            order by p.seq desc limit 1)))
    ), touched (project, ord, key) as (
      select source_project, 4, new.issue_key where members_change
      union
      select m.project_key, 5, m.key from member_moved m
      union
      select i.project_key, 6, i.key
      from changed_priority c
      join public.priority_members m on m.priority_id = c.id
      join public.issues i on i.key = m.issue_key
      where i.status <> 'done'
    ), numbered (project, ord, key, place, total) as (
      -- The keys of one project differ only in the number, so a shorter key has the lower one.
      select t.project, t.ord, t.key,
        row_number() over (partition by t.project, t.ord order by length(t.key), t.key),
        count(*) over (partition by t.project, t.ord)
      from touched t
    ), lines (project, ord, changes, line) as (
      select source_project, 0,
        jsonb_build_array(jsonb_build_object(
          'kind', case new.type when 'issue.created' then 'created' else 'closed' end,
          'issue', new.issue_key, 'title', coalesce(new.payload->>'title', ''))),
        case new.type when 'issue.created' then 'Created ' else 'Closed ' end || new.issue_key || ': ' || coalesce(new.payload->>'title', '')
      where new.type in ('issue.created', 'issue.closed')
      union all
      select source_project, o.ord,
        jsonb_build_array(jsonb_build_object('kind', 'level', 'issue', new.issue_key, 'field', o.field, 'after', o.name)),
        o.line
      from own_level o
      union all
      select b.project_key, 3,
        jsonb_agg(jsonb_build_object('kind', 'level', 'issue', b.key, 'field', 'resolved_priority', 'after', level.name) order by b.key),
        'The priority of ' || string_agg(b.key, ', ' order by b.key) || ' is now ' || level.name
      from (select distinct key, project_key from level_below where status <> 'done') b cross join level
      group by b.project_key, level.name
      union all
      select n.project, n.ord,
        jsonb_agg(jsonb_build_object('kind', case n.ord when 6 then 'priority' else 'membership' end, 'issue', n.key) order by n.place),
        case n.ord when 6 then 'A strategic priority of ' else 'The strategic priorities of ' end || string_agg(n.key, ', ' order by n.place)
          || case when n.total > most_named then ' and ' || (n.total - most_named) || ' more' else '' end || ' changed'
      from numbered n
      where n.place <= most_named
      group by n.project, n.ord, n.total
    )
    select l.project, jsonb_path_query_array(jsonb_agg(l.changes order by l.ord), '$[*][*]') as changes,
      string_agg(l.line, E'\n' order by l.ord) as words
    from lines l
    where l.project is not null
      and exists (select 1 from public.project_controllers c where c.project_key = l.project and c.publication_revision is not null)
    group by l.project
    order by l.project
  loop
    perform public.append_controller_feed(feed.project, new.id, new.type,
      case when source_project is null or source_project = feed.project then new.actor
        else '{"kind": "system", "id": "controller-feed"}'::jsonb end,
      feed.changes, feed.words);
  end loop;
  return null;
end;
$function$;

-- legion-envoy-v103.0.0 names these functions in the triggers of the dropped table alone.
-- squawk-ignore ban-drop-function
drop function public.priority_tuples_priority_members_recompute();
