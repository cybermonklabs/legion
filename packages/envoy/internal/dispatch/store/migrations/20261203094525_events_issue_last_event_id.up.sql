-- 20261203094525_events_issue_last_event_id.up.sql — keeps issues.last_event_id equal to the
-- largest events.id for each issue (or null when the issue has no event) across every writer of
-- events (INFRA-7548).
--
-- Three statement triggers on events alone cover every path:
--
--   - after insert (referencing new table as appended): sets each affected issue's last_event_id
--     to greatest(coalesce(i.last_event_id, (select max(e.id) from events e where e.issue_key =
--     i.key group by e.issue_key)), a.max_id), writing the row only where last_event_id is null
--     or below a.max_id. When events.Broker.QueueAppendWithLogins has already set last_event_id
--     in the same statement's issue CTE, the condition is false and no second row version is
--     written. Every other writer - a pod of the older build during a rolling deploy, COPY with
--     explicit out-of-order ids, and bare inserts - is kept in step in one set-based update per
--     statement. Where the stored value is null (an issue the boot fill has not reached yet),
--     coalesce reads the issue's existing events too, so a write of a lower explicit id never
--     leaves the column below an existing one.
--   - after truncate: clears every non-null issues.last_event_id to null so a reset of the event
--     log (`truncate events restart identity cascade`) never leaves stale ids above new events.
--   - after delete (referencing old table as removed): recomputes max(e.id) for each affected
--     issue and writes only where the value changed, so deleting an issue's newest event moves
--     last_event_id to the event before it, or to null when none remains.
--
-- Only create function and create trigger statements, on events alone, so the pre-deploy census
-- exempts the migration from its table-size limit (internal/pgmigrate/exempt.go): neither statement
-- reads an existing row of events. Existing rows are filled outside migrations by
-- store.FillIssueLastEventIDs at boot before the server listens.
create function events_issue_last_event_id_insert() returns trigger language plpgsql as $$
begin
  update issues i
  set last_event_id = greatest(
    -- The group by turns off the planner's min/max rewrite (order by id desc limit 1), whose
    -- backward scan of the primary key would pass every newer event of other issues.
    coalesce(i.last_event_id, (select max(e.id) from events e where e.issue_key = i.key group by e.issue_key)),
    a.max_id
  )
  from (
    select issue_key, max(id) as max_id
    from appended
    where issue_key is not null
    group by issue_key
  ) a
  where i.key = a.issue_key
    and (i.last_event_id is null or a.max_id > i.last_event_id);
  return null;
end;
$$;

create trigger events_issue_last_event_id_insert
  after insert on events
  referencing new table as appended
  for each statement
  execute function events_issue_last_event_id_insert();

create function events_issue_last_event_id_truncate() returns trigger language plpgsql as $$
begin
  update issues
  set last_event_id = null
  where last_event_id is not null;
  return null;
end;
$$;

create trigger events_issue_last_event_id_truncate
  after truncate on events
  for each statement
  execute function events_issue_last_event_id_truncate();

create function events_issue_last_event_id_delete() returns trigger language plpgsql as $$
begin
  update issues i
  set last_event_id = r.max_id
  from (
    select d.issue_key,
      -- The group by turns off the planner's min/max rewrite (order by id desc limit 1), whose
      -- backward scan of the primary key would pass every newer event of other issues.
      (select max(e.id) from events e where e.issue_key = d.issue_key group by e.issue_key) as max_id
    from (
      select distinct issue_key
      from removed
      where issue_key is not null
    ) d
  ) r
  where i.key = r.issue_key
    and i.last_event_id is distinct from r.max_id;
  return null;
end;
$$;

create trigger events_issue_last_event_id_delete
  after delete on events
  referencing old table as removed
  for each statement
  execute function events_issue_last_event_id_delete();
