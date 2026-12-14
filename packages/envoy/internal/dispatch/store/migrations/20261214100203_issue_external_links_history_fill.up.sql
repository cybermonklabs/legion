-- 20261214100203_issue_external_links_history_fill.up.sql
--
-- Fills 20261214100003's issue_external_links_history with the row of each event stored before
-- 20261214100103's trigger, by that trigger's selection rule and with its columns, which are the
-- issue_external_links shadow's. `on conflict (event_id) do nothing` keeps each row the trigger has
-- written since its migration committed. The statement only reads events, so it locks no table but
-- the history (pgmigrate.TouchedTables), and it runs under the runner's five-minute statement bound
-- (pgmigrate.MigrationStatementTimeout).
insert into public.issue_external_links_history (event_id, event_seq, created_at, kind, issue_key, urls, kinds)
select e.id, e.seq, e.created_at, e.type, e.issue_key,
       array(select x.link->>'url' from jsonb_array_elements(
         case jsonb_typeof(e.payload->'external_links') when 'array' then e.payload->'external_links' else '[]'::jsonb end)
         with ordinality as x(link, position) order by x.position),
       array(select x.link->>'kind' from jsonb_array_elements(
         case jsonb_typeof(e.payload->'external_links') when 'array' then e.payload->'external_links' else '[]'::jsonb end)
         with ordinality as x(link, position) order by x.position)
from public.events e
where e.type in ('issue.created', 'issue.updated', 'issue.closed')
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing;
