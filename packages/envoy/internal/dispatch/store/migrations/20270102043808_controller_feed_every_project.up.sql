-- 20270102043808_controller_feed_every_project.up.sql: Dispatch writes a project's controller feeds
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
-- A priority created, or written with no title, rank or deletion in its transaction, reaches no
-- project: both functions end before they read the issues that serve it.
--
-- events_controller_feed is the text of 20270101164500_controller_feed_names_no_priority with these
-- changes, so a feed still names no strategic priority; this version sorts after it, so a fresh
-- database ends on this text too. events_controller_feed_lock is the text of
-- 20261231161220_controller_feed_recipient_check with these changes.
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

  if new.type = 'priority.updated' and new.payload->>'change' is distinct from 'deleted'
      and not (new.payload->>'change' = 'updated' and exists (
        select 1 from public.priority_tuples t
        where t.from_kind = 'priority' and t.from_id = new.payload->>'id' and t.kind in ('title', 'rank')
          and t.to_kind = 'value' and t.xmin = pg_current_xact_id()::xid)) then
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
  most_named constant integer := 20;
  own_changes jsonb;
  own_words text;
  feed record;
begin
  if new.type = 'priority.updated' and new.payload->>'change' is distinct from 'deleted'
      and not (new.payload->>'change' = 'updated' and exists (
        select 1 from public.priority_tuples t
        where t.from_kind = 'priority' and t.from_id = new.payload->>'id' and t.kind in ('title', 'rank')
          and t.to_kind = 'value' and t.xmin = this_xact)) then
    return null;
  end if;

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
    ), shifted (id) as (
      -- The priorities the issue serves, by its own facts or through its parents, that the write
      -- turned: each issue below turns with it unless it or an issue between them serves it too.
      select d.id
      from (select distinct x.id from facts x where x.key = new.issue_key or x.key in (select a.key from above a)) d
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
            from public.priority_tuples t
            where t.from_kind = 'priority' and t.from_id = new.payload->>'id' and t.kind in ('title', 'rank')
              and t.to_kind = 'value' and t.xmin = this_xact
            order by t.kind, t.seq desc
          ) written
          where written.to_id is distinct from (
            select p.to_id from public.priority_tuples p
            where p.from_kind = 'priority' and p.from_id = new.payload->>'id' and p.kind = written.kind
              and p.to_kind = 'value' and p.xmin <> this_xact
            order by p.seq desc limit 1)))
    ), touched (project, ord, key) as (
      select source_project, 4, new.issue_key where members_change and exists (select 1 from shifted)
      union
      select m.project_key, 5, m.key from member_moved m
      union
      select i.project_key, 6, i.key
      from changed_priority c
      join public.priority_members m on m.priority_id = c.id
      join public.issues i on i.key = m.issue_key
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
