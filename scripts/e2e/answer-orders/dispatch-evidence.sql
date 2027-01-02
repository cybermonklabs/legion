-- One snapshot of the Dispatch rows that decide "One answer" (INFRA-204) for one origin, in one
-- repeatable-read, read-only transaction. psql variables: origin (uuid of the message or comment
-- that was delivered), recipient (role:NAME, the delivery's original recipient), kind (message or
-- comment). Deleted posts count. Prints one JSON object. See scripts/e2e/docs/answer-orders.md.
\set ON_ERROR_STOP on
\pset tuples_only on
\pset format unaligned
begin transaction isolation level repeatable read read only;
with selected as (
  select :'origin'::uuid as origin, :'recipient'::text as recipient, :'kind'::text as kind,
         case :'kind' when 'message' then 'dispatch.message_reply' when 'comment' then 'dispatch.comment_reply' end as route
), selected_grant as (
  -- Every grant of the origin on the route, whatever its recipient: a grant that names another
  -- recipient than the delivery record's target must be visible to the reader.
  select g.* from answer_grants g, selected s
  where g.route = s.route and g.origin = s.origin::text
), posts as (
  select m.id, m.body, m.author, m.created_at, m.deleted_at from messages m, selected s
  where s.kind = 'message' and m.in_reply_to = s.origin
  union all
  select c.id, c.body, c.author, c.created_at, c.deleted_at from comments c, selected s
  where s.kind = 'comment' and c.answers = s.origin
), attempts as (
  select m.attempt, m.delivery, m.session_id, m.state, m.error, m.reply_id from message_deliveries m, selected s
  where s.kind = 'message' and m.message_id = s.origin
  union all
  select c.attempt, c.delivery, c.session_id, c.state, c.error, c.reply_id from comment_deliveries c, selected s
  where s.kind = 'comment' and c.comment_id = s.origin and c.target = s.recipient
)
select jsonb_build_object(
  'database', current_database(),
  'read_at', clock_timestamp(),
  'origin', s.origin, 'recipient', s.recipient, 'kind', s.kind, 'route', s.route,
  'intents', coalesce((select jsonb_agg(to_jsonb(i) order by i.attempt) from (
    select d.attempt, d.target, d.addressee, d.delivery, d.dedupe_id, d.state, d.last_error, d.answer_eligible
    from delivery_intents d
    where d.post_kind = s.kind and d.post_id = s.origin and d.target = s.recipient
  ) i), '[]'::jsonb),
  'attempts', coalesce((select jsonb_agg(to_jsonb(a) order by a.attempt) from attempts a), '[]'::jsonb),
  'grants', coalesce((select jsonb_agg(to_jsonb(g)) from selected_grant g), '[]'::jsonb),
  'original_bindings', coalesce((select jsonb_agg(to_jsonb(b)) from answer_original_bindings b
    join selected_grant g using (recipient, delivery)), '[]'::jsonb),
  'runtime_bindings', coalesce((select jsonb_agg(to_jsonb(b) order by b.session, b.principal) from answer_runtime_bindings b
    join selected_grant g using (recipient, delivery)), '[]'::jsonb),
  'authorized_attempts', coalesce((select jsonb_agg(to_jsonb(a) order by a.attempt) from answer_delivery_attempts a
    join selected_grant g using (recipient, delivery, route, origin)), '[]'::jsonb),
  'reservations', coalesce((select jsonb_agg(to_jsonb(k)) from answer_post_keys k
    join selected_grant g using (recipient, delivery, route, origin)), '[]'::jsonb),
  'callback_receipts', coalesce((select jsonb_agg(to_jsonb(r) order by r.attempt) from answer_callback_receipts r
    where r.route = s.route and r.origin = s.origin::text), '[]'::jsonb),
  'posts', coalesce((select jsonb_agg(to_jsonb(p) order by p.created_at, p.id) from posts p), '[]'::jsonb)
) from selected s;
commit;
