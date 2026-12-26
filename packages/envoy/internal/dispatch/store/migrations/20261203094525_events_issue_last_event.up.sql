-- 20261203094525_events_issue_last_event.up.sql — keeps 20261203094524's issue_last_event equal
-- to the largest events.id of each issue, with no row for an issue that has no event, across every
-- insert, delete and truncate of events (INFRA-7548).
--
-- Three statement triggers on events alone keep it. No trigger covers an update of
-- events.issue_key, which would move an event to another issue, and the delete trigger takes no
-- lock of the issue, so a delete that races an append of the same issue can leave the row below
-- the issue's newest event. No production statement updates events.issue_key or deletes an event.
--
--   - after insert (referencing new table as appended): writes, for each issue the statement
--     inserted events of, greatest(coalesce(<the issue's stored id>, (select max(e.id) from events
--     e where e.issue_key = <the issue> group by e.issue_key)), <the largest id the statement
--     inserted for it>), upserting the issue's row only where it has none or a lower id, so an
--     insert that lands beside another writer of the row keeps the higher of the two.
--     events.Broker.QueueAppendWithLogins has already written its event's id to the row in the
--     statement that appends it, so the trigger finds the row current and writes nothing for it.
--     Every other writer - a pod of the older build during a rolling deploy, COPY with explicit
--     ids out of order, and bare inserts - is kept in step in one set-based upsert per statement.
--     Where the issue has no row (one whose events the boot fill has not reached yet), coalesce
--     reads the issue's existing events too, so a write of a lower explicit id never leaves the
--     row below an existing one.
--   - after delete (referencing old table as removed): reads again the largest remaining event id
--     of each issue the statement deleted events of, writes it where it moved, and deletes the
--     issue's row where no event remains, so deleting an issue's newest event moves the row to the
--     event before it, or removes it.
--   - after truncate: deletes every row, so a reset of the event log (`truncate events restart
--     identity cascade`) never leaves an id above the new log's events.
--
-- Each project key a trigger writes is the issue's own, read from issues by the issue's key.
--
-- Only create function and create trigger statements, the triggers on events alone: neither
-- statement reads an existing row of events. The rows of the events stored before the triggers
-- are written outside migrations by store.FillIssueLastEventIDs at boot, before the server
-- listens.
create function events_issue_last_event_insert() returns trigger language plpgsql as $$
begin
  insert into issue_last_event as l (key, project_key, last_event_id)
  select i.key, i.project_key, greatest(
    -- The group by turns off the planner's min/max rewrite (order by id desc limit 1), whose
    -- backward scan of the primary key would pass every newer event of other issues.
    coalesce(s.last_event_id, (select max(e.id) from events e where e.issue_key = a.issue_key group by e.issue_key)),
    a.max_id
  )
  from (
    select issue_key, max(id) as max_id
    from appended
    where issue_key is not null
    group by issue_key
  ) a
  join issues i on i.key = a.issue_key
  left join issue_last_event s on s.key = a.issue_key
  where s.key is null or a.max_id > s.last_event_id
  on conflict (key) do update set last_event_id = excluded.last_event_id
    where l.last_event_id < excluded.last_event_id;
  return null;
end;
$$;

create trigger events_issue_last_event_insert
  after insert on events
  referencing new table as appended
  for each statement
  execute function events_issue_last_event_insert();

create function events_issue_last_event_truncate() returns trigger language plpgsql as $$
begin
  delete from issue_last_event;
  return null;
end;
$$;

create trigger events_issue_last_event_truncate
  after truncate on events
  for each statement
  execute function events_issue_last_event_truncate();

create function events_issue_last_event_delete() returns trigger language plpgsql as $$
begin
  with remaining as (
    select d.issue_key as key,
      -- The group by turns off the planner's min/max rewrite (order by id desc limit 1), whose
      -- backward scan of the primary key would pass every newer event of other issues.
      (select max(e.id) from events e where e.issue_key = d.issue_key group by e.issue_key) as max_id
    from (
      select distinct issue_key
      from removed
      where issue_key is not null
    ) d
  ), emptied as (
    delete from issue_last_event l
    using remaining r
    where l.key = r.key
      and r.max_id is null
  )
  insert into issue_last_event as l (key, project_key, last_event_id)
  select i.key, i.project_key, r.max_id
  from remaining r
  join issues i on i.key = r.key
  where r.max_id is not null
  on conflict (key) do update set last_event_id = excluded.last_event_id
    where l.last_event_id <> excluded.last_event_id;
  return null;
end;
$$;

create trigger events_issue_last_event_delete
  after delete on events
  referencing old table as removed
  for each statement
  execute function events_issue_last_event_delete();
