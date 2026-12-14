-- 20261214100209_messages_history_fill.up.sql
--
-- Fills 20261214100009's messages_history with the row of each event stored before
-- 20261214100109's trigger, by that trigger's selection rule and with its columns
-- (dispatch://INFRA-7377, R4). `on conflict (event_id) do nothing` keeps each row the trigger has
-- written since its migration committed.
--
-- body is taken where the messages shadow takes the body an event left: the message's row where
-- no edit or delete follows the event, else the post_body_history row the next one kept, else the
-- payload's body, '' where the payload holds only its first part (reason T). The replaced columns
-- copy each post_body_history row of a message once, onto one of its edits and deletes, paired
-- from the newest: the n-th newest row onto the n-th newest edit or delete, as the trigger copies
-- the newest row onto each, so the trigger's copies and the fill's never take one row twice. Edits
-- made before post_body_history began kept no row and are the oldest, so they take none. The
-- shadow reads the copies in their own (edited_at, id) order, so the pairing decides no answer.
--
-- The statement only reads events, messages and post_body_history, so it locks no table but the
-- history (pgmigrate.TouchedTables), and it runs under the runner's five-minute statement bound
-- (pgmigrate.MigrationStatementTimeout). It casts the payload as the trigger does, so no payload
-- value raises, and the message's id is a uuid only where it is a uuid's own lower-case text, as
-- the shadow's text comparison matched it.
insert into public.messages_history (event_id, event_seq, created_at, kind, issue_key, message_id, edited_at, body_truncated,
    payload_body, body, replaced_body, replaced_edited_at, replaced_id)
select e.id, e.seq, e.created_at, e.type, e.issue_key, post.id,
       (case when pg_input_is_valid(e.payload->>'edited_at', 'timestamptz')
                  and e.payload->>'edited_at' !~* '(now|today|tomorrow|yesterday)'
             then e.payload->>'edited_at' end)::timestamptz,
       post.truncated, e.payload->>'body',
       coalesce(case when later.id is null then (select m.body from public.messages m where m.id = post.id)
                     else (select h.body from public.post_body_history h where h.message_id = post.id
                           order by h.edited_at desc, h.id desc offset later.after limit 1) end,
                case when post.truncated then '' else coalesce(e.payload->>'body', '') end),
       replaced.body, replaced.edited_at, replaced.id
from public.events e
cross join lateral (
  select (case when e.payload->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
               then e.payload->>'id' end)::uuid as id,
         coalesce((case when pg_input_is_valid(e.payload->>'body_truncated', 'boolean')
                        then e.payload->>'body_truncated' end)::boolean, false) as truncated
) post
left join lateral (
  select n.id, (select count(*) from public.events x
                where x.payload->>'id' = e.payload->>'id' and x.type in ('message.edited', 'message.deleted') and x.id > n.id) as after
  from public.events n
  where n.payload->>'id' = e.payload->>'id' and n.type in ('message.edited', 'message.deleted') and n.id > e.id
  order by n.id limit 1
) later on true
left join lateral (
  select h.id, h.body, h.edited_at from public.post_body_history h
  where h.message_id = post.id and e.type in ('message.edited', 'message.deleted')
  order by h.edited_at desc, h.id desc
  offset (select count(*) from public.events x
          where x.payload->>'id' = e.payload->>'id' and x.type in ('message.edited', 'message.deleted') and x.id > e.id)
  limit 1
) replaced on true
where e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
  and (e.payload->>'id' is not null) is true
on conflict (event_id) do nothing;
