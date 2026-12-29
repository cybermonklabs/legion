-- Gives the issues of a copy of the small database priorities over time, and moves some parents. The state events and the present rows agree at the end, as the server's own writes leave them.
\set ON_ERROR_STOP 1
begin;
set local session_replication_role = replica;
create temp table h on commit drop as
  select i.key, abs(hashtextextended(i.key, 41)) as n, i.created_at, i.parent_key, (select count(*) from public.events e where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed')) as states from public.issues i;
create temp table roots on commit drop as select key, created_at, row_number() over (order by created_at, key) - 1 as nth, count(*) over () as many from h where parent_key is null;
create temp table s on commit drop as
  select e.id, e.issue_key as key, row_number() over (partition by e.issue_key order by e.seq) as nth, h.states, h.n, h.parent_key, h.created_at from public.events e join h on h.key = e.issue_key where e.type in ('issue.created', 'issue.updated', 'issue.closed');
-- of ten issues: two hold one priority all along, two lose it half way, two gain one half way, one changes it, three never have one
update public.events e set payload = e.payload || jsonb_build_object('priority', case
    when s.n % 10 in (0, 1) then to_jsonb((s.n / 10) % 4)
    when s.n % 10 in (2, 3) and s.nth <= s.states / 2 then to_jsonb((s.n / 10) % 4)
    when s.n % 10 in (4, 5) and s.nth > s.states / 2 then to_jsonb((s.n / 10) % 4)
    when s.n % 10 = 6 then to_jsonb((s.n / 10 + case when s.nth > s.states / 2 then 1 else 0 end) % 4)
    else 'null'::jsonb end) from s where s.id = e.id;
-- one child of seven goes under another root half way, one older than itself, so no circle can form
update public.events e set payload = e.payload || jsonb_build_object('parent', r.key)
  from s join roots r on r.nth = (s.n / 100) % r.many where s.id = e.id and s.parent_key is not null and s.n % 7 = 0 and s.nth > s.states / 2 and r.created_at < s.created_at and r.key <> s.key
   and not exists (select from public.issues c where c.parent_key = s.key and c.key = r.key);
-- one issue of three stands in a second project, so a list of one project meets parents that it does not hold. A key names its project, which this throwaway copy sets aside
insert into public.projects select (jsonb_populate_record(p, jsonb_build_object('key', 'PRIOB', 'name', 'A second project'))).* from public.projects p order by key limit 1;
alter table public.issues disable trigger user;
update public.issues i set project_key = 'PRIOB', number = 500000 + m.nth from (select key, row_number() over (order by key) as nth from h where n % 3 = 0) m where m.key = i.key;
update public.issues i set priority = (l.payload->>'priority')::smallint, parent_key = l.payload->>'parent'
  from (select distinct on (e.issue_key) e.issue_key, e.payload from public.events e where e.type in ('issue.created', 'issue.updated', 'issue.closed') order by e.issue_key, e.seq desc) l where l.issue_key = i.key;
alter table public.issues enable trigger user;
commit;
vacuum analyze public.issues;
vacuum analyze public.events;
select 'PRIO present', count(*), 'with a priority', count(priority), 'with a parent', count(parent_key) from public.issues;
