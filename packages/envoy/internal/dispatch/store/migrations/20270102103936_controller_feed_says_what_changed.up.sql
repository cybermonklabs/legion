-- 20270102103936_controller_feed_says_what_changed.up.sql: a controller.feed event says what changed for
-- the issues that it names. For a strategic priority that the issues serve, it says that the priority was
-- renamed, moved to another rank or deleted. For an issue, it says that the issue now serves another
-- strategic priority, that it no longer serves one, or that it now serves one directly that it served
-- through an issue above it, or the reverse. Each change holds the same kind: field is title, rank or
-- deleted for a priority, and after is serves, does not serve, serves directly or serves through an
-- issue above for an issue. When the data does not tell what changed for an issue (a priority that is
-- not live, or an older parent that no event names), the line says only that its strategic priorities
-- changed, as before, and its change holds the issue alone.
--
-- The feed still names no strategic priority, whoever gets it: no id, title or rank of one. Each line
-- names the 20 issues with the lowest numbers, and how many more there are. Which write gives a feed to
-- which project stays as it was, and so do the lines on an issue created or closed and on an issue's
-- own rank. The feeds already written keep their text.
--
-- The function keeps its signature, its owner's rights, its search_path and its grants, and its trigger
-- stays in place. It takes no table lock.
create or replace function public.events_controller_feed() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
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
    ), shifted (id, now, live) as (
      -- The priorities the issue serves, by its own facts or through its parents, that the write
      -- turned, whether the issue serves each one now, and whether the priority is live: each issue
      -- below turns with it unless it or an issue between them serves it too.
      select d.id, s.now,
        exists (select 1 from public.priority_nodes n where n.kind = 'priority' and n.id = d.id and n.state = 'live')
      from (select distinct x.id from facts x where x.key = new.issue_key or x.key in (select a.key from above a)) d
      cross join lateral (
        select
          exists (select 1 from facts x where x.key = new.issue_key and x.id = d.id and x.now)
            or exists (select 1 from above a join facts x on x.key = a.key and x.id = d.id where a.era = 'after' and x.now),
          exists (select 1 from facts x where x.key = new.issue_key and x.id = d.id and x.before)
            or exists (select 1 from above a join facts x on x.key = a.key and x.id = d.id where a.era = 'before' and x.before)
      ) s (now, before)
      where s.now <> s.before
    ), member_moved (key, project_key, now, live) as (
      select b.key, b.project_key, s.now, s.live
      from member_below b cross join shifted s
      where b.status <> 'done' and b.project_key is distinct from source_project
        and not exists (select 1 from facts x where x.key = any(b.path) and x.id = s.id and x.now)
    ), own_turned (id, now, live) as (
      -- The priorities that the issue serves before and after the write, of which the write turned the
      -- issue's own fact alone: it now serves one directly that it served through an issue above it, or
      -- the reverse.
      select x.id, x.now,
        exists (select 1 from public.priority_nodes n where n.kind = 'priority' and n.id = x.id and n.state = 'live')
      from facts x
      where x.key = new.issue_key and x.now <> x.before
        and not exists (select 1 from shifted s where s.id = x.id)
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
    ), changed_priority (id, change) as (
      -- What the write changed of the priority: it deleted it, or it wrote another title or rank.
      select new.payload->>'id', 'deleted'
      where new.type = 'priority.updated' and new.payload->>'change' = 'deleted'
      union all
      select new.payload->>'id', written.kind
      from (
        select distinct on (t.kind) t.kind, t.to_id
        from public.priority_tuples t
        where new.type = 'priority.updated' and new.payload->>'change' = 'updated'
          and t.from_kind = 'priority' and t.from_id = new.payload->>'id' and t.kind in ('title', 'rank')
          and t.to_kind = 'value' and t.xmin = this_xact
        order by t.kind, t.seq desc
      ) written
      where written.to_id is distinct from (
        select p.to_id from public.priority_tuples p
        where p.from_kind = 'priority' and p.from_id = new.payload->>'id' and p.kind = written.kind
          and p.to_kind = 'value' and p.xmin <> this_xact
        order by p.seq desc limit 1)
    ), membership (project, ord, change, key) as (
      -- What the feed says of each issue whose strategic priorities the write changed: that it serves a
      -- priority that it did not serve, that it no longer serves one, or that the issue of the write
      -- serves one directly or only through an issue above it. A priority that is not live gives no
      -- such change, and neither does a write whose older parent no event names. The issue of the write
      -- always has a row, as it had before.
      select source_project, 4, case when s.live then case when s.now then 'serves' else 'does not serve' end end, new.issue_key
      from shifted s
      where members_change
      union
      select source_project, 4, case when o.live then case when o.now then 'serves directly' else 'serves through an issue above' end end, new.issue_key
      from own_turned o
      where members_change
      union
      select source_project, 4, null, new.issue_key
      where members_change
      union
      select m.project_key, 5, case when m.live then case when m.now then 'serves' else 'does not serve' end end, m.key
      from member_moved m
    ), touched (project, ord, change, key) as (
      -- change is what the feed says of each issue: one of the changes above; 'changed' for an issue with
      -- none of them, when the data does not tell what changed; or what the write did to a priority that
      -- the issue serves.
      select c.project, c.ord, coalesce(c.change, 'changed'), c.key
      from membership c
      where c.change is not null or not exists (
        select 1 from membership d
        where d.project is not distinct from c.project and d.ord = c.ord and d.key = c.key and d.change is not null)
      union
      select i.project_key, 6, c.change, i.key
      from changed_priority c
      join public.priority_members m on m.priority_id = c.id
      join public.issues i on i.key = m.issue_key
      where i.status <> 'done'
    ), numbered (project, ord, change, key, place, total) as (
      -- The keys of one project differ only in the number, so a shorter key has the lower one.
      select t.project, t.ord, t.change, t.key,
        row_number() over (partition by t.project, t.ord, t.change order by length(t.key), t.key),
        count(*) over (partition by t.project, t.ord, t.change)
      from touched t
    ), named (project, ord, sub, change, changes, names, one) as (
      select n.project, n.ord,
        case n.change when 'serves' then 1 when 'does not serve' then 2 when 'serves directly' then 3
          when 'serves through an issue above' then 4 when 'changed' then 5 when 'deleted' then 1 when 'title' then 2 else 3 end,
        n.change,
        jsonb_agg(case n.ord
            when 6 then jsonb_build_object('kind', 'priority', 'issue', n.key, 'field', n.change)
            else jsonb_build_object('kind', 'membership', 'issue', n.key)
              || case when n.change = 'changed' then '{}'::jsonb else jsonb_build_object('after', n.change) end end
          order by n.place),
        string_agg(n.key, ', ' order by n.place)
          || case when n.total > most_named then ' and ' || (n.total - most_named) || ' more' else '' end,
        n.total = 1
      from numbered n
      where n.place <= most_named
      group by n.project, n.ord, n.change, n.total
    ), lines (project, ord, sub, changes, line) as (
      select source_project, 0, 0,
        jsonb_build_array(jsonb_build_object(
          'kind', case new.type when 'issue.created' then 'created' else 'closed' end,
          'issue', new.issue_key, 'title', coalesce(new.payload->>'title', ''))),
        case new.type when 'issue.created' then 'Created ' else 'Closed ' end || new.issue_key || ': ' || coalesce(new.payload->>'title', '')
      where new.type in ('issue.created', 'issue.closed')
      union all
      select source_project, o.ord, 0,
        jsonb_build_array(jsonb_build_object('kind', 'level', 'issue', new.issue_key, 'field', o.field, 'after', o.name)),
        o.line
      from own_level o
      union all
      select b.project_key, 3, 0,
        jsonb_agg(jsonb_build_object('kind', 'level', 'issue', b.key, 'field', 'resolved_priority', 'after', level.name) order by b.key),
        'The priority of ' || string_agg(b.key, ', ' order by b.key) || ' is now ' || level.name
      from (select distinct key, project_key from level_below where status <> 'done') b cross join level
      group by b.project_key, level.name
      union all
      select g.project, g.ord, g.sub, g.changes,
        case
          when g.ord = 6 then 'A strategic priority that ' || g.names || case when g.one then ' serves' else ' serve' end || ' was '
            || case g.change when 'deleted' then 'deleted' when 'title' then 'renamed' else 'moved to another rank' end
          when g.change = 'serves' then g.names || case when g.one then ' now serves' else ' now serve' end || ' another strategic priority'
          when g.change = 'does not serve' then g.names || case when g.one then ' no longer serves' else ' no longer serve' end || ' a strategic priority'
          when g.change = 'changed' then 'The strategic priorities of ' || g.names || ' changed'
          -- Only the issue of the write gets these two, so one issue alone.
          when g.change = 'serves directly' then g.names || ' now serves directly a strategic priority that it served through an issue above it'
          else g.names || ' now serves through an issue above it a strategic priority that it served directly'
        end
      from named g
    )
    select l.project, jsonb_path_query_array(jsonb_agg(l.changes order by l.ord, l.sub), '$[*][*]') as changes,
      string_agg(l.line, E'\n' order by l.ord, l.sub) as words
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
$$;
