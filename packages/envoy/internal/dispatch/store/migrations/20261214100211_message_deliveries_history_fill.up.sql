-- 20261214100211_message_deliveries_history_fill.up.sql
--
-- Fills 20261214100011's message_deliveries_history with the row of each receipt stored before
-- 20261214100111's trigger, by that trigger's selection rule and with its columns
-- (dispatch://INFRA-7377, R4). `on conflict (event_id) do nothing` keeps each row the trigger has
-- written since its migration committed. The statement only reads events, so it locks no table but
-- the history (pgmigrate.TouchedTables), and it runs under the runner's five-minute statement bound
-- (pgmigrate.MigrationStatementTimeout). It casts the payload as the trigger does, so no payload
-- value raises, and the message's id and the attempt are a uuid and an integer only where each is
-- that type's own text, as the shadow's text comparison matched them.
insert into public.message_deliveries_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, project_key, message_id,
    attempt, delivery, session_id, state, error, duplicate)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.artifact_id, e.project_key,
       (case when e.payload->>'message_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
             then e.payload->>'message_id' end)::uuid,
       (case when e.payload->>'attempt' ~ '^-?(0|[1-9][0-9]*)$' and pg_input_is_valid(e.payload->>'attempt', 'integer')
             then e.payload->>'attempt' end)::integer,
       e.payload->>'delivery', e.payload->>'session_id', e.payload->>'state', e.payload->>'error',
       (case when pg_input_is_valid(e.payload->>'duplicate', 'boolean') then e.payload->>'duplicate' end)::boolean
from public.events e
where e.type in ('message.delivery')
  and (e.issue_key is not null or (e.issue_key is null and e.seq = 0 and e.artifact_id is null and e.project_key is null)) is true
on conflict (event_id) do nothing;
