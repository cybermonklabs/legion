-- replaces: 20261231044551_controller_feeds.up.sql sha256:e5635f8db0e4bb43a86aaa04560e2d7851116f84d2adfac007877db17f65f1aa
-- A database that ran the first text has the same functions and triggers: only the wait for the
-- lock differs.
-- 20261231044551_controller_feeds.up.sql: the triggers that write a project controller's three
-- automatic feeds: an issue of its project created, an issue of its project closed, and a priority
-- change that touches its project.
--
-- A priority change is an issue.updated or issue.closed whose `changed` names the issue's own
-- priority, the priority it resolves to, or the priorities it serves (`advances`, own or
-- inherited, which a move under another parent changes too), and a priority.updated that deletes,
-- renames or moves a priority that an open issue of the project serves. A quiet issue.updated, whose
-- `changed` names only resolved_priority and priority_from, is the copy a priority write leaves on
-- each issue below that takes its priority; the write's own event already reaches the projects of
-- those issues, so the copies write no feed. A priority.updated that changes only a description or
-- an owner, or writes a title or rank the priority already had, writes none.
--
-- One feed event goes to each project the change touches, and to no other project: the project of
-- the issue, the project of each open issue below that takes its new priority or starts or stops
-- serving a priority through it, and for a priority.updated the project of each open issue that
-- serves the priority. Only a project whose controller record a Legion daemon has published gets
-- one; the record survives a release of the role, so a vacant role keeps its feeds for the next
-- holder. A feed names only the issues of its own project, and names the writer of another
-- project's issue as the feed's system actor: the controller may not read that project.
--
-- events_controller_feed is deferred to the commit, when every event of the write and every row it
-- moved is in place, and runs as its owner, so the feed reaches a project whatever the writer may
-- read. Writing the feed then also leaves every `currval` of events that the write's own statements
-- read naming the event they appended. It tells the facts this transaction wrote by their xmin,
-- which is the top transaction's id because no writer of these rows takes a savepoint.
--
-- events_controller_feed_lock takes the projects rows that the feed may number, in key order, when
-- the event is appended. At the commit the deferred recomputes of priority_members and
-- issue_resolved take their advisory lock before the feed runs, and a create holds its project's
-- row from its numbering to its own commit, which takes the same advisory lock: a feed that waited
-- for the row only at the commit would wait for the create while the create waited for it.
--
-- Locks: SHARE ROW EXCLUSIVE on events alone, for this short transaction. Every write that appends
-- an event waits behind a try that waits for that lock, so a try gives up after 500 ms and the
-- runner tries again.
set local lock_timeout = '500ms';

create function public.events_controller_feed_lock() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  changed jsonb := case when jsonb_typeof(new.payload->'changed') = 'array' then new.payload->'changed' else '[]'::jsonb end;
begin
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
    and exists (select 1 from public.project_controllers c where c.project_key = p.key and c.publication_revision is not null)
  order by p.key
  for no key update of p;
  return null;
end;
$$;

create function public.events_controller_feed() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  changed jsonb := case when jsonb_typeof(new.payload->'changed') = 'array' then new.payload->'changed' else '[]'::jsonb end;
  issue_change boolean := new.type in ('issue.updated', 'issue.closed');
  members_change boolean := new.type in ('issue.updated', 'issue.closed') and changed ? 'advances';
  source_project text := case when new.type <> 'priority.updated' then new.payload->>'project' end;
  this_xact xid := pg_current_xact_id()::xid;
  feed record;
  next_seq integer;
begin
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
      where members_change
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
        where m.priority_id = priority.id and i.status <> 'done'
      ) served_by
      where exists (select 1 from priority_fields)
    )
    select l.project, jsonb_path_query_array(jsonb_agg(l.changes order by l.ord), '$[*][*]') as changes,
      string_agg(l.line, E'\n' order by l.ord) as words
    from lines l
    where l.project is not null
      and exists (select 1 from public.project_controllers c where c.project_key = l.project and c.publication_revision is not null)
    group by l.project
    order by l.project
  loop
    update public.projects set last_seq = last_seq + 1 where key = feed.project returning last_seq into next_seq;
    if not found then
      continue;
    end if;
    insert into public.events (project_key, seq, type, actor, payload, notify)
    values (feed.project, next_seq, 'controller.feed', '{"kind": "system", "id": "controller-feed"}'::jsonb,
      jsonb_build_object(
        'project', feed.project,
        'write', jsonb_build_object('event_type', new.type, 'event_id', new.id,
          'actor', case when source_project is null or source_project = feed.project then new.actor
            else '{"kind": "system", "id": "controller-feed"}'::jsonb end),
        'changes', feed.changes,
        'text', feed.words),
      true);
  end loop;
  return null;
end;
$$;

revoke execute on function public.events_controller_feed_lock() from public;
revoke execute on function public.events_controller_feed() from public;

create trigger events_controller_feed_lock
  after insert on public.events
  for each row
  when (new.type in ('issue.created', 'issue.closed', 'priority.updated')
    or (new.type = 'issue.updated' and (new.payload->'changed' ? 'priority' or new.payload->'changed' ? 'advances'
      or (new.payload->'changed' ? 'resolved_priority' and (new.payload->'changed') - 'resolved_priority' - 'priority_from' <> '[]'::jsonb))))
  execute function public.events_controller_feed_lock();

create constraint trigger events_controller_feed
  after insert on public.events
  deferrable initially deferred
  for each row
  when (new.type in ('issue.created', 'issue.closed', 'priority.updated')
    or (new.type = 'issue.updated' and (new.payload->'changed' ? 'priority' or new.payload->'changed' ? 'advances'
      or (new.payload->'changed' ? 'resolved_priority' and (new.payload->'changed') - 'resolved_priority' - 'priority_from' <> '[]'::jsonb))))
  execute function public.events_controller_feed();
