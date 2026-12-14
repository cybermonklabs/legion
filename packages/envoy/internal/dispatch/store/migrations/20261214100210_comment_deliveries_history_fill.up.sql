-- 20261214100210_comment_deliveries_history_fill.up.sql
--
-- Fills 20261214100010's comment_deliveries_history with the row of each event stored before
-- 20261214100110's trigger, by that trigger's selection rule and with its columns
-- (dispatch://INFRA-7377, R4). `on conflict (event_id) do nothing` keeps each row the trigger has
-- written since its migration committed. The statement only reads events, so it locks no table but
-- the history (pgmigrate.TouchedTables), and it runs under the runner's five-minute statement bound
-- (pgmigrate.MigrationStatementTimeout). It casts the payload as the trigger does, so no payload
-- value raises, and the comment's id and the attempt are a uuid and an integer only where each is
-- that type's own text, as the shadow's text comparison matched them.
insert into public.comment_deliveries_history (event_id, event_seq, created_at, kind, issue_key, artifact_id, comment_id, target,
    attempt, delivery, session_id, state, error, reply_id, duplicate)
select e.id, e.seq, e.created_at, e.type, e.issue_key, e.artifact_id,
       (case when named.comment ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then named.comment end)::uuid,
       named.receipt->>'target',
       (case when named.receipt->>'attempt' ~ '^-?(0|[1-9][0-9]*)$' and pg_input_is_valid(named.receipt->>'attempt', 'integer')
             then named.receipt->>'attempt' end)::integer,
       named.receipt->>'delivery', named.receipt->>'session_id', named.receipt->>'state', named.receipt->>'error',
       (case when pg_input_is_valid(named.receipt->>'reply_id', 'uuid') then named.receipt->>'reply_id' end)::uuid,
       (case when pg_input_is_valid(named.receipt->>'duplicate', 'boolean') then named.receipt->>'duplicate' end)::boolean
from public.events e
cross join lateral (
  select case when e.type = 'comment.delivery' then e.payload->>'comment_id' else e.payload->>'id' end as comment,
         case when e.type = 'comment.delivery' then e.payload end as receipt
) named
where e.type in ('comment.delivery', 'comment.created', 'comment.answered')
  and (e.issue_key is not null or e.artifact_id is not null or e.payload->>'id' is not null) is true
on conflict (event_id) do nothing;
