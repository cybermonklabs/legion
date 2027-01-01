-- 20261227160230_events_issue_last_event_schema.up.sql — the three trigger functions of
-- 20261203094525 name each table with its schema.
--
-- Why it exists. A trigger function runs under its caller's search_path. The three named
-- issue_last_event, events and issues bare, so under an empty search_path every insert, delete and
-- truncate of events failed in them with "relation ... does not exist".
--
-- What it changes. Each body is 20261203094525's with public. before its tables, and nothing else:
-- that migration's header says what each function does. appended and removed are the triggers'
-- transition tables, which have no schema. The insert function's set enable_seqscan = off stands in
-- its replacement too, since create or replace drops a setting that it does not repeat, and the
-- insert could then read the whole events table. The triggers stay as they are.
--
-- What it locks. No table: create or replace function reads and locks none, and a write beside it
-- runs the old body or the new one, which write the same rows.
--
-- To undo: nothing. The build before it runs on these functions as they are, so there is no down
-- file.
create or replace function public.events_issue_last_event_insert() returns trigger language plpgsql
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
    where not exists (select 1 from public.issue_last_event s where s.key = n.issue_key)
  ), later as materialized (
    select e.issue_key, max(e.id) as id
    from (
      -- offset 0 keeps the filter on the issue out of this scan, so it can use the primary key
      -- alone: through the index on (issue_key, seq) it would read every event of the issue.
      select e.issue_key, e.id
      from public.events e
      where exists (select 1 from rowless)
        and e.id > (select min(r.id) from rowless r)
      order by e.id desc
      offset 0
    ) e
    where e.issue_key in (select r.issue_key from rowless r)
    group by e.issue_key
  )
  insert into public.issue_last_event as l (key, project_key, last_event_id)
  select i.key, i.project_key, greatest(n.id, later.id)
  from inserted n
  join public.issues i on i.key = n.issue_key
  left join public.issue_last_event s on s.key = n.issue_key
  left join later on later.issue_key = n.issue_key
  where s.key is null or n.id > s.last_event_id
  on conflict (key) do update set last_event_id = excluded.last_event_id
    where l.last_event_id < excluded.last_event_id;
  return null;
end;
$$;

create or replace function public.events_issue_last_event_truncate() returns trigger language plpgsql as $$
begin
  delete from public.issue_last_event;
  return null;
end;
$$;

create or replace function public.events_issue_last_event_delete() returns trigger language plpgsql as $$
begin
  with remaining as (
    select d.issue_key as key,
      -- The group by turns off the planner's min/max rewrite (order by id desc limit 1), whose
      -- backward scan of the primary key would pass every newer event of other issues.
      (select max(e.id) from public.events e where e.issue_key = d.issue_key group by e.issue_key) as max_id
    from (
      select distinct issue_key
      from removed
      where issue_key is not null
    ) d
  ), emptied as (
    delete from public.issue_last_event l
    using remaining r
    where l.key = r.key
      and r.max_id is null
  )
  insert into public.issue_last_event as l (key, project_key, last_event_id)
  select i.key, i.project_key, r.max_id
  from remaining r
  join public.issues i on i.key = r.key
  where r.max_id is not null
  on conflict (key) do update set last_event_id = excluded.last_event_id
    where l.last_event_id <> excluded.last_event_id;
  return null;
end;
$$;
