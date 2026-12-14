-- 20261214100206_asks_history_fill.up.sql
--
-- Fills 20261214100006's asks_history with the row of each event stored before
-- 20261214100106's trigger, by that trigger's selection rule and with its columns, which are the
-- asks shadow's (dispatch://INFRA-7377, R4). `on conflict (event_id) do nothing` keeps each row the
-- trigger has written since its migration committed. Each typed column is cast as the trigger
-- casts it, a CASE that yields the payload's text only where pg_input_is_valid passes and the text
-- names no time relative to the clock, so no stored payload makes the fill raise. The statement
-- only reads events, so it locks no table but the history (pgmigrate.TouchedTables), and it runs
-- under the runner's five-minute statement bound (pgmigrate.MigrationStatementTimeout).
insert into public.asks_history (event_id, event_seq, created_at, kind, item_id, question, options, multiple, urgency, anchor,
                                 state, answer, resolution, edited_at, approval, block_id, block_artifact_id, asked_of,
                                 asked_of_by, asked_of_at)
select e.id, e.seq, e.created_at, e.type, e.payload->>'id', s.payload->>'question', s.payload->'options',
       (case when pg_input_is_valid(s.payload->>'multiple', 'boolean') then s.payload->>'multiple' end)::boolean,
       s.payload->>'urgency', s.payload->'anchor', s.payload->>'state', s.payload->'answer', s.payload->'resolution',
       (case when pg_input_is_valid(s.payload->>'edited_at', 'timestamptz')
                  and s.payload->>'edited_at' !~* '(now|today|tomorrow|yesterday)'
             then s.payload->>'edited_at' end)::timestamptz,
       s.payload->'approval', s.payload->>'block_id',
       (case when pg_input_is_valid(s.payload->'block_artifact'->>'id', 'uuid') then s.payload->'block_artifact'->>'id' end)::uuid,
       s.payload->>'asked_of', s.payload->>'asked_of_by',
       (case when pg_input_is_valid(s.payload->>'asked_of_at', 'timestamptz')
                  and s.payload->>'asked_of_at' !~* '(now|today|tomorrow|yesterday)'
             then s.payload->>'asked_of_at' end)::timestamptz
from public.events e
cross join lateral (select case when e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back',
                                                'ask.asked_of', 'ask.anchor_refreshed')
                               then e.payload end as payload) s
where e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of',
                 'ask.anchor_refreshed', 'comment.created', 'comment.answered')
  and (e.payload->>'id' is not null) is true
on conflict (event_id) do nothing;
