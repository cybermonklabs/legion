-- 20261214100204_issue_components_history_fill.up.sql
--
-- Fills 20261214100004's issue_components_history with the row of each event stored before
-- 20261214100104's trigger, by that trigger's selection rule and with its columns, which are the
-- issue_components shadow's. `on conflict (event_id) do nothing` keeps each row the trigger has
-- written since its migration committed. The statement only reads events, so it locks no table but
-- the history (pgmigrate.TouchedTables), and it runs under the runner's five-minute statement bound
-- (pgmigrate.MigrationStatementTimeout).
insert into public.issue_components_history (event_id, event_seq, created_at, kind, issue_key, mode, reason, inherited_from)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.payload->'components'->>'mode',
       e.payload->'components'->>'reason', e.payload->'components'->>'inherited_from'
from public.events e
where e.type in ('issue.created', 'issue.updated', 'issue.closed')
  and (e.issue_key is not null) is true
on conflict (event_id) do nothing;
