-- 20261214100202_issue_links_history_fill.up.sql
--
-- Fills 20261214100002's issue_links_history with the row of each event stored before
-- 20261214100102's trigger, by that trigger's selection rule and with its columns, which are the
-- issue_links shadow's. `on conflict (event_id) do nothing` keeps each row the trigger has written
-- since its migration committed. The statement only reads events, so it locks no table but the
-- history (pgmigrate.TouchedTables), and it runs under the runner's five-minute statement bound
-- (pgmigrate.MigrationStatementTimeout).
insert into public.issue_links_history (event_id, event_seq, created_at, kind, issue_key, target_keys)
select e.id, e.seq, e.created_at, e.type, e.issue_key,
       array(select b.target_key from jsonb_array_elements_text(
         case jsonb_typeof(e.payload->'blocked_by') when 'array' then e.payload->'blocked_by' else '[]'::jsonb end)
         with ordinality as b(target_key, position) order by b.position)
from public.events e
where e.type in ('issue.created', 'issue.updated', 'issue.closed')
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing;
