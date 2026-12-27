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
--     inserted events of, the largest id it inserted for that issue, upserting the issue's row only
--     where it has none or a lower id, so an insert that lands beside another writer of the row
--     keeps the higher of the two.
--     events.Broker.QueueAppendWithLogins has already written its event's id to the row in the
--     statement that appends it, so the trigger finds the row current and writes nothing for it.
--     Every other writer - a pod of the older build during a rolling deploy, COPY with explicit
--     ids out of order, and bare inserts - is kept in step in one set-based upsert per statement.
--     Where the issue has no row (one whose events the boot fill has not reached yet), it reads
--     the events above the inserted id too, so a write of a lower explicit id never leaves the row
--     below an existing one. An issue can have hundreds of thousands of events and an append holds
--     its row, so the trigger never reads an issue's events by the issue: it walks the primary key
--     from the newest event down to the lowest id it needs, once for the whole statement, which for
--     an id drawn from the sequence passes only the events of writers beside it. Where every issue
--     of the statement has its row, as after each append of this build, it reads no event.
--     The planner does not know that lowest id and expects a third of events above it, so where the
--     rows lie far from the order of their ids it would read the whole table; enable_seqscan is off
--     in the function to keep the read on the primary key.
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
create function events_issue_last_event_insert() returns trigger language plpgsql
  set enable_seqscan = off as $$
begin
  with inserted as materialized (
    select a.issue_key, max(a.id) as id
    from appended a
    where a.issue_key is not null
    group by a.issue_key
  ), rowless as materialized (
    select n.issue_key, n.id
    from inserted n
    where not exists (select 1 from issue_last_event s where s.key = n.issue_key)
  ), later as materialized (
    select e.issue_key, max(e.id) as id
    from (
      -- offset 0 keeps the filter on the issue out of this scan, so it can use the primary key
      -- alone: through the index on (issue_key, seq) it would read every event of the issue.
      select e.issue_key, e.id
      from events e
      where exists (select 1 from rowless)
        and e.id > (select min(r.id) from rowless r)
      order by e.id desc
      offset 0
    ) e
    where e.issue_key in (select r.issue_key from rowless r)
    group by e.issue_key
  )
  insert into issue_last_event as l (key, project_key, last_event_id)
  select i.key, i.project_key, greatest(n.id, later.id)
  from inserted n
  join issues i on i.key = n.issue_key
  left join issue_last_event s on s.key = n.issue_key
  left join later on later.issue_key = n.issue_key
  where s.key is null or n.id > s.last_event_id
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
