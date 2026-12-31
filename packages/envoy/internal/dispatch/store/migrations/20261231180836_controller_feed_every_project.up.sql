-- 20261231180836_controller_feed_every_project.up.sql: Dispatch writes a project's controller feeds
-- whether or not a Legion daemon has published the project's controller record, so a project's
-- feeds wait for its first controller as they wait for its next one (INFRA-9487).
--
-- A rename, move or deletion of a priority reaches each project with an issue that serves the
-- priority, open or closed. A write of an issue's `advances` that leaves every issue serving the
-- same priorities, as when the issue serves a priority it already takes from above, gives no line
-- of its own: the issue's membership line needs a priority that the write turned for it.
--
-- An issue created or closed, and a change of an issue's own priority alone, reach only the
-- issue's project: both functions take that project without planning the reads of priorities and
-- of the issues below, as 20261231161220_controller_feed_recipient_check did for the first two.
-- These replacements take no table lock and keep the triggers and their grants in place.
create or replace function public.events_controller_feed_lock() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  changed jsonb := case when jsonb_typeof(new.payload->'changed') = 'array' then new.payload->'changed' else '[]'::jsonb end;
begin
  if new.type = 'issue.created' or (new.type in ('issue.updated', 'issue.closed')
      and not (changed ?| array['resolved_priority', 'advances'])) then
    perform 1 from public.projects p
    where p.key = new.payload->>'project'
    for no key update of p;
    return null;
  end if;

  perform 1
  from public.projects p
  where p.key in (
      select new.payload->>'project' where new.type <> 'priority.updated'
      union all
      select i.project_key
      from public.priority_members m join public.issues i on i.key = m.issue_key
      where new.type = 'priority.updated' and m.priority_id = new.payload->>'id'
      union all
      select w.project_key from (
        with recursive below (key, project_key, depth) as (
          select c.key, c.project_key, 1
          from public.issues c
          where new.type in ('issue.updated', 'issue.closed') and (changed ? 'resolved_priority' or changed ? 'advances')
            and c.parent_key = new.issue_key
          union all
          select c.key, c.project_key, b.depth + 1
          from below b join public.issues c on c.parent_key = b.key
          where b.depth < 32
        )
        select project_key from below
      ) w
    )
  order by p.key
  for no key update of p;
  return null;
end;
$$;

create or replace function public.events_controller_feed() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  changed jsonb := case when jsonb_typeof(new.payload->'changed') = 'array' then new.payload->'changed' else '[]'::jsonb end;
  issue_change boolean := new.type in ('issue.updated', 'issue.closed');
  members_change boolean := new.type in ('issue.updated', 'issue.closed') and changed ? 'advances';
  source_project text := case when new.type <> 'priority.updated' then new.payload->>'project' end;
  this_xact xid := pg_current_xact_id()::xid;
  own_changes jsonb;
  own_words text;
  feed record;
begin
  if new.type = 'issue.created' or (issue_change and not (changed ?| array['resolved_priority', 'advances'])) then
    select jsonb_agg(l.change order by l.ord), string_agg(l.line, E'\n' order by l.ord)
    into own_changes, own_words
    from (
      select 0, jsonb_build_object(
          'kind', case new.type when 'issue.created' then 'created' else 'closed' end,
          'issue', new.issue_key, 'title', coalesce(new.payload->>'title', '')),
        case new.type when 'issue.created' then 'Created ' else 'Closed ' end
          || new.issue_key || ': ' || coalesce(new.payload->>'title', '')
      where new.type in ('issue.created', 'issue.closed')
      union all
      select 1, jsonb_build_object('kind', 'level', 'issue', new.issue_key, 'field', 'priority',
          'after', coalesce('P' || (new.payload->>'priority'), 'none')),
        coalesce('The own priority of ' || new.issue_key || ' is now P' || (new.payload->>'priority'),
          new.issue_key || ' no longer has a priority of its own')
      where issue_change and changed ? 'priority'
    ) l (ord, change, line);
    if own_changes is not null then
      perform public.append_controller_feed(source_project, new.id, new.type, new.actor, own_changes, own_words);
    end if;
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
          select p.asserted from public.priority_tuples p
          where p.from_kind = 'issue' and p.from_id = f.from_id and p.kind = 'advances' and p.to_kind = 'priority'
            and p.to_id = f.to_id and p.xmin <> this_xact
          order by p.seq desc
          limit 1), false)
      from (
        select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
        from concerned c
        join public.priority_tuples t on t.from_kind = 'issue' and t.from_id = c.key and t.kind = 'advances' and t.to_kind = 'priority'
        order by t.from_id, t.to_id, t.seq desc
      ) f
    ), shifted (id, title, serves) as (
      -- The priorities the issue serves, by its own facts or through its parents, that the write
      -- turned: each issue below turns with it unless it or an issue between them serves it too.
      select d.id, coalesce(n.attributes->>'title', d.id), s.now
      from (select distinct x.id from facts x where x.key = new.issue_key or x.key in (select a.key from above a)) d
      cross join lateral (
        select
          exists (select 1 from facts x where x.key = new.issue_key and x.id = d.id and x.now)
            or exists (select 1 from above a join facts x on x.key = a.key and x.id = d.id where a.era = 'after' and x.now),
          exists (select 1 from facts x where x.key = new.issue_key and x.id = d.id and x.before)
            or exists (select 1 from above a join facts x on x.key = a.key and x.id = d.id where a.era = 'before' and x.before)
      ) s (now, before)
      left join public.priority_nodes n on n.kind = 'priority' and n.id = d.id
      where s.now <> s.before
    ), member_moved (key, project_key, id, title, serves) as (
      select b.key, b.project_key, s.id, s.title, s.serves
      from member_below b cross join shifted s
      where b.status <> 'done' and b.project_key is distinct from source_project
        and not exists (select 1 from facts x where x.key = any(b.path) and x.id = s.id and x.now)
    ), served (id, title) as (
      select a.value->>'id', coalesce(n.attributes->>'title', a.value->>'id')
      from jsonb_array_elements(case when issue_change and jsonb_typeof(new.payload->'advances') = 'array'
        then new.payload->'advances' else '[]'::jsonb end) a
      left join public.priority_nodes n on n.kind = 'priority' and n.id = a.value->>'id'
    ), membership (changes, words) as (
      select coalesce(
          (select jsonb_agg(jsonb_build_object('kind', 'membership', 'issue', new.issue_key, 'priority', s.id) order by s.title, s.id) from served s),
          jsonb_build_array(jsonb_build_object('kind', 'membership', 'issue', new.issue_key))),
        coalesce('serves ' || (select string_agg(s.title, ', ' order by s.title, s.id) from served s), 'serves no priority')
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
    ), priority (id, title) as (
      select new.payload->>'id', coalesce(n.attributes->>'title', new.payload->>'id')
      from (select 1) one
      left join public.priority_nodes n on n.kind = 'priority' and n.id = new.payload->>'id'
      where new.type = 'priority.updated'
    ), priority_fields (ord, field, before, after) as (
      select 0, 'deleted', 'false', 'true' from priority where new.payload->>'change' = 'deleted'
      union all
      select f.ord, f.field, f.before, f.after
      from (
        select case written.kind when 'title' then 1 else 2 end, written.kind,
          (select p.to_id from public.priority_tuples p
           where p.from_kind = 'priority' and p.from_id = written.from_id and p.kind = written.kind
             and p.to_kind = 'value' and p.xmin <> this_xact
           order by p.seq desc limit 1),
          written.to_id
        from priority
        cross join lateral (
          select distinct on (t.kind) t.from_id, t.kind, t.to_id, t.seq
          from public.priority_tuples t
          where t.from_kind = 'priority' and t.from_id = priority.id and t.kind in ('title', 'rank')
            and t.to_kind = 'value' and t.xmin = this_xact
          order by t.kind, t.seq desc
        ) written
        where new.payload->>'change' = 'updated'
      ) f (ord, field, before, after)
      where f.before is distinct from f.after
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
      select source_project, 4, membership.changes, new.issue_key || ' now ' || membership.words
      from membership
      where members_change and exists (select 1 from shifted)
      union all
      select m.project_key, 5,
        jsonb_agg(jsonb_build_object('kind', 'membership', 'issue', m.key, 'priority', m.id,
          'after', case when m.serves then 'serves' else 'does not serve' end) order by m.key, m.title, m.id),
        string_agg(m.key || case when m.serves then ' now serves ' else ' no longer serves ' end || m.title, E'\n' order by m.key, m.title, m.id)
      from (select distinct key, project_key, id, title, serves from member_moved) m
      group by m.project_key
      union all
      select served_by.project_key, 6,
        (select jsonb_agg(jsonb_strip_nulls(jsonb_build_object('kind', 'priority', 'priority', priority.id, 'title', priority.title,
            'field', f.field, 'before', f.before, 'after', f.after)) order by f.ord) from priority_fields f),
        (select string_agg(case f.field
            when 'deleted' then 'Deleted priority ' || priority.title
            when 'title' then 'Renamed priority ' || coalesce(f.before, priority.id) || ' to ' || f.after
            else 'Moved priority ' || priority.title || ' in the priority order' end, E'\n' order by f.ord) from priority_fields f)
      from priority
      cross join lateral (
        select distinct i.project_key
        from public.priority_members m join public.issues i on i.key = m.issue_key
        where m.priority_id = priority.id
      ) served_by
      where exists (select 1 from priority_fields)
    )
    select l.project, jsonb_path_query_array(jsonb_agg(l.changes order by l.ord), '$[*][*]') as changes,
      string_agg(l.line, E'\n' order by l.ord) as words
    from lines l
    where l.project is not null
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
$$;

drop trigger events_controller_feed on public.events;

create constraint trigger events_controller_feed
  after insert on public.events
  deferrable initially deferred
  for each row
  when (new.type <> 'controller.feed')
  execute function public.events_controller_feed();

create or replace function public.events_controller_feed() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  target record;
begin
  for target in
    select p.key from public.projects p
    where p.key = coalesce(new.project_key, new.payload->>'project', (select i.project_key from public.issues i where i.key = new.issue_key))
      or (new.project_key is null and new.issue_key is null and new.payload->>'project' is null)
    order by p.key
  loop
    perform public.append_controller_feed(target.key, new.id, new.type, new.actor,
      jsonb_build_array(jsonb_build_object('kind', 'control', 'issue', coalesce(new.issue_key, ''))),
      'Control copy of ' || new.type);
  end loop;
  return null;
end;
$$;
