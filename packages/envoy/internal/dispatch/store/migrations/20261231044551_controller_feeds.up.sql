-- 20261231044551_controller_feeds.up.sql: the trigger that writes a project controller's three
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
-- an owner writes none.
--
-- One feed event goes to each project the change touches, and to no other project: the project of
-- the issue, the project of each open issue below that takes its new priority or serves what it
-- serves, and for a priority.updated the project of each open issue that serves the priority. Only
-- a project whose controller record a Legion daemon has published gets one; the record survives a
-- release of the role, so a vacant role keeps its feeds for the next holder.
--
-- The trigger is deferred to the commit, when every event of the write and every row it moved is
-- in place, and runs as its owner, so the feed reaches a project whatever the writer may read.
-- Writing the feed then also leaves every `currval` of events that the write's own statements read
-- naming the event they appended.
--
-- Locks: SHARE ROW EXCLUSIVE on events alone, for this short transaction.
create function public.events_controller_feed() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  changed jsonb := case when jsonb_typeof(new.payload->'changed') = 'array' then new.payload->'changed' else '[]'::jsonb end;
  issue_change boolean := new.type in ('issue.updated', 'issue.closed');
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
    ), member_below (key, project_key, status, depth) as (
      select c.key, c.project_key, c.status, 1
      from public.issues c
      where issue_change and changed ? 'advances' and c.parent_key = new.issue_key
      union all
      select c.key, c.project_key, c.status, b.depth + 1
      from member_below b join public.issues c on c.parent_key = b.key
      where b.depth < 32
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
    ), priority (id, title) as (
      select new.payload->>'id', coalesce(n.attributes->>'title', new.payload->>'id')
      from (select 1) one
      left join public.priority_nodes n on n.kind = 'priority' and n.id = new.payload->>'id'
      where new.type = 'priority.updated'
    ), priority_fields (ord, field, before, after) as (
      select 0, 'deleted', 'false', 'true' from priority where new.payload->>'change' = 'deleted'
      union all
      select case written.kind when 'title' then 1 else 2 end, written.kind,
        (select p.to_id from public.priority_tuples p
         where p.from_kind = 'priority' and p.from_id = written.from_id and p.kind = written.kind
           and p.to_kind = 'value' and p.seq < written.seq
         order by p.seq desc limit 1),
        written.to_id
      from priority
      cross join lateral (
        select distinct on (t.kind) t.from_id, t.kind, t.to_id, t.seq
        from public.priority_tuples t
        where t.from_kind = 'priority' and t.from_id = priority.id and t.kind in ('title', 'rank')
          and t.to_kind = 'value' and t.xmin = pg_current_xact_id()::xid
        order by t.kind, t.seq desc
      ) written
      where new.payload->>'change' = 'updated'
    ), lines (project, ord, changes, line) as (
      select new.payload->>'project', 0,
        jsonb_build_array(jsonb_build_object(
          'kind', case new.type when 'issue.created' then 'created' else 'closed' end,
          'issue', new.issue_key, 'title', coalesce(new.payload->>'title', ''))),
        case new.type when 'issue.created' then 'Created ' else 'Closed ' end || new.issue_key || ': ' || coalesce(new.payload->>'title', '')
      where new.type in ('issue.created', 'issue.closed')
      union all
      select new.payload->>'project', 1,
        jsonb_build_array(jsonb_build_object('kind', 'level', 'issue', new.issue_key, 'field', 'resolved_priority', 'after', level.name)),
        'The priority of ' || new.issue_key || ' is now ' || level.name
      from level
      where issue_change and (changed ? 'priority' or changed ? 'resolved_priority')
      union all
      select b.project_key, 2,
        jsonb_agg(jsonb_build_object('kind', 'level', 'issue', b.key, 'field', 'resolved_priority', 'after', level.name) order by b.key),
        'The priority of ' || string_agg(b.key, ', ' order by b.key) || ', under ' || new.issue_key || ', is now ' || level.name
      from (select distinct key, project_key from level_below where status <> 'done') b cross join level
      group by b.project_key, level.name
      union all
      select new.payload->>'project', 3, membership.changes, new.issue_key || ' now ' || membership.words
      from membership
      where issue_change and changed ? 'advances'
      union all
      select b.project_key, 4, membership.changes,
        new.issue_key || ', above ' || string_agg(b.key, ', ' order by b.key) || ', now ' || membership.words
      from (select distinct key, project_key from member_below where status <> 'done') b cross join membership
      where b.project_key is distinct from new.payload->>'project'
      group by b.project_key, membership.changes, membership.words
      union all
      select served_by.project_key, 5,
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
        'write', jsonb_build_object('event_type', new.type, 'event_id', new.id, 'actor', new.actor),
        'changes', feed.changes,
        'text', feed.words),
      true);
  end loop;
  return null;
end;
$$;

revoke execute on function public.events_controller_feed() from public;

create constraint trigger events_controller_feed
  after insert on public.events
  deferrable initially deferred
  for each row
  when (new.type in ('issue.created', 'issue.closed', 'priority.updated')
    or (new.type = 'issue.updated' and (new.payload->'changed' ? 'priority' or new.payload->'changed' ? 'advances'
      or (new.payload->'changed' ? 'resolved_priority' and (new.payload->'changed') - 'resolved_priority' - 'priority_from' <> '[]'::jsonb))))
  execute function public.events_controller_feed();
