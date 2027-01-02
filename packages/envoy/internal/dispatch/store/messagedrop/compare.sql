with tables (name) as (
  values ('messages'), ('message_deliveries'), ('message_blocks'), ('message_send_request_keys'), ('user_agent_thread_dismissed'),
    ('comments'), ('comment_mentions'), ('comment_deliveries'), ('comment_blocks'), ('comment_block_texts'), ('comment_send_request_keys'),
    ('user_agent_comment_thread_dismissed'), ('post_body_history'), ('item_person_mentions'), ('going_request_posts'), ('ask_rewrites'),
    ('server_processes'), ('events'), ('event_delivery'), ('event_delivery_state'), ('comment_block_texts_owed'), ('moved_posts_copy'), ('release_pass_receipts'), ('key_fills'),
    ('key_fill_control'), ('graph_nodes')
), judged as (
  select tables.name,
    not row_security_active('public.' || tables.name) or exists (
      select from pg_policy policy
      where policy.polrelid = ('public.' || tables.name)::regclass and policy.polname = 'dispatch_other_roles'
        and policy.polpermissive and policy.polcmd = '*' and policy.polroles = '{0}'
        and replace(pg_get_expr(policy.polqual, policy.polrelid), 'public.', '') in (
          '(NOT ( SELECT dispatch_request_role() AS dispatch_request_role))',
          '(NOT ( SELECT (dispatch_request_role() OR (CURRENT_USER = ''dispatch_open''::name))))')
        and not public.dispatch_request_role() and current_user <> 'dispatch_open'
    ) as admitted,
    row_security_active('public.' || tables.name) and exists (
      select from pg_policy policy
      where policy.polrelid = ('public.' || tables.name)::regclass and not policy.polpermissive and policy.polcmd in ('*', 'r')
        and (policy.polroles = '{0}' or exists (select from unnest(policy.polroles) role where pg_has_role(current_user, role, 'usage')))
        and not (tables.name = 'going_request_posts' and policy.polname = 'dispatch_read_logins_evidence')
    ) as restricted
  from tables where to_regclass('public.' || tables.name) is not null
), hidden as (
  select string_agg(judged.name, ', ' order by judged.name) as names
  from judged where not judged.admitted or judged.restricted
)
select line.name, line.value
from hidden cross join lateral (values ('time', now()::text), ('database', current_database()::text)) line (name, value)
where case when hidden.names is null then true else ('this login does not see every row of ' || hidden.names)::integer is null end;

select 'messages' as name, count(*)::text as value from public.messages
union all
select 'attempts', count(*)::text from public.message_deliveries
union all
select 'dismissals', count(*)::text from public.user_agent_thread_dismissed;

with recursive threads (id, head, session) as (
  select sent.id, sent.id, case when sent.issue_key is null and sent.target like 'session:_%' then substring(sent.target from 9) end
  from public.messages sent where sent.in_reply_to is null
  union all
  select sent.id, threads.head, threads.session from threads join public.messages sent on sent.in_reply_to = threads.id
), posts as (
  select rule.place, rule.reason, array_agg(sent.id) filter (where rule.differs) as ids,
    rule.reason <> 'facts' or coalesce(bool_and(state.has_facts), true) as sees
  from public.messages sent
  left join public.comments post on post.id = sent.id
  left join threads on threads.id = sent.id
  cross join lateral (select
    coalesce(post.edited_at > coalesce(sent.edited_at, '-infinity'), false) as edited_later,
    post.deleted_at is not null and sent.deleted_at is null as deleted_later,
    sent.in_reply_to is not null and sent.author ->> 'kind' = 'session' as is_answer,
    sent.project_key is null and sent.owner is null or sent.target_project_keys is null as waits,
    (select exists (select from pg_attribute where attrelid = 'public.comments'::regclass and attname = 'writer_recorded')) as has_facts
  ) state
  cross join lateral jsonb_populate_record(null::public.messages, case when post.direct_session_id is not null then to_jsonb(post) end) fact
  cross join lateral (values
    (1, 'no comment', post.id is null),
    (2, 'author', post.author is distinct from sent.author),
    (3, 'time', post.created_at is distinct from sent.created_at
      or post.edited_at is distinct from sent.edited_at and not state.edited_later),
    (4, 'text', post.body is distinct from sent.body and not ((state.edited_later or state.deleted_later) and exists (
      select from public.post_body_history earlier where earlier.comment_id = sent.id and earlier.body = sent.body))),
    (5, 'deletion', (post.deleted_at, post.deleted_by) is distinct from (sent.deleted_at, sent.deleted_by) and not state.deleted_later),
    (6, 'issue', post.issue_key is distinct from sent.issue_key),
    (7, 'conversation', post.direct_session_id is distinct from threads.session),
    (8, 'thread', post.answers is distinct from sent.in_reply_to or post.reply_to is distinct from nullif(threads.head, sent.id)),
    (9, 'recipient', post.answer_target is distinct from case when state.is_answer then sent.target end
      or sent.target is not null and not exists (
        select from public.comment_mentions mention
        where mention.comment_id = sent.id and mention.target = sent.target and (mention.added_at is null or state.is_answer))
      and (exists (select from public.message_deliveries held where held.message_id = sent.id)
        or not state.is_answer and sent.target is distinct from 'session:' || post.direct_session_id)),
    (10, 'broadcast', (post.broadcast_id, post.broadcast_position) is distinct from (sent.broadcast_id, sent.broadcast_position)),
    (11, 'quote', (post.replies_to_quote, post.replies_to_occurrence) is distinct from (sent.replies_to_quote, sent.replies_to_occurrence)),
    (12, 'facts', state.has_facts and post.direct_session_id is not null and case when state.waits then
        sent.writer_project_known is not null
          and (fact.writer_project, fact.writer_person, fact.writer_project_known)
            is distinct from (sent.writer_project, sent.writer_person, sent.writer_project_known)
        or sent.writer_recorded is not null and fact.writer_recorded is distinct from sent.writer_recorded
        or (sent.writer_origin in ('unseen-session', 'absent-session')
            or sent.writer_origin in ('conversation', 'missing-project') and sent.writer_project is not null)
          and fact.writer_origin is distinct from sent.writer_origin
        or sent.recipient_decided is not null
          and (fact.recipient_project, fact.recipient_person, fact.recipient_decided)
            is distinct from (sent.recipient_project, sent.recipient_person, sent.recipient_decided)
      else
        (fact.writer_project, fact.writer_person, fact.writer_recorded, fact.writer_project_known, fact.writer_origin,
            fact.recipient_project, fact.recipient_person, fact.recipient_decided)
          is distinct from (sent.writer_project, sent.writer_person, sent.writer_recorded, sent.writer_project_known, sent.writer_origin,
            sent.recipient_project, sent.recipient_person, sent.recipient_decided)
      end)
  ) rule (place, reason, differs)
  where rule.place = 1 or post.id is not null
  group by rule.place, rule.reason
)
select line.name, line.value
from posts cross join lateral (
  select 'differences, ' || posts.reason as name, case when posts.sees then coalesce(cardinality(posts.ids), 0)::text else 'not seen' end as value, 0 as part
  union all
  select 'difference, ' || posts.reason, unnest(posts.ids)::text, 1
) line
order by posts.place, line.part, line.value;

with attempts as (
  select rule.place, rule.reason, array_agg(distinct held.message_id) filter (where rule.differs) as ids
  from public.message_deliveries held
  join public.messages sent on sent.id = held.message_id
  join public.comments post on post.id = held.message_id
  left join public.comment_deliveries own on own.comment_id = held.message_id and own.target = sent.target and own.attempt = held.attempt
  cross join lateral (select
    held.state <> 'pending' and own.state is not distinct from held.state as ended,
    own.reply_id is not null and held.reply_id is null or own.accepted_at is not null and held.accepted_at is null as taken_later
  ) state
  cross join lateral (values
    (1, 'attempt', own.attempt is null or own.created_at is distinct from held.created_at or own.requested_by is distinct from held.requested_by
      or own.state = 'pending' and held.state <> 'pending'),
    (2, 'attempt''s values', state.ended and (
      own.delivery is distinct from held.delivery
      or own.duplicate is distinct from held.duplicate
      or held.reply_id is not null and own.reply_id is distinct from held.reply_id
      or held.accepted_at is not null and own.accepted_at is distinct from held.accepted_at
      or held.accepted_as is not null and own.accepted_as is distinct from held.accepted_as
      or held.urgency is not null and own.urgency is distinct from held.urgency
      or held.connected_only is not null and own.connected_only is distinct from held.connected_only
      or held.withdrawn_at is not null and own.withdrawn_at is distinct from held.withdrawn_at
      or held.command_outcome is not null and own.command_outcome is distinct from held.command_outcome
      or held.command_outcome_at is not null and own.command_outcome_at is distinct from held.command_outcome_at
      or not state.taken_later and (
        held.envelope_id is not null and own.envelope_id is distinct from held.envelope_id
        or held.claimed_at is not null and own.claimed_at is distinct from held.claimed_at
        or held.session_id <> '' and 'session:' || held.session_id is distinct from sent.target
          and own.session_id is distinct from held.session_id
        or held.error is not null and own.error is distinct from held.error))),
    (3, 'error''s author', state.ended and held.error = own.error and (
      held.error_author is not null and own.error_author is distinct from held.error_author
      or not (case when held.error_author is null and own.error_author is not null then array_remove(array_remove(held.copied_project_keys, null), '*') else array_remove(held.copied_project_keys, null) end)
        <@ coalesce(own.copied_project_keys, '{}')))
  ) rule (place, reason, differs)
  group by rule.place, rule.reason
)
select line.name, line.value
from attempts cross join lateral (
  select 'differences, ' || attempts.reason as name, coalesce(cardinality(attempts.ids), 0)::text as value, 0 as part
  union all
  select 'difference, ' || attempts.reason, unnest(attempts.ids)::text, 1
) line
order by attempts.place, line.part, line.value;

with rows_of_messages as (
  select 1 as place, 'dismissal' as reason, held.message_id, own.dismissed_at < held.dismissed_at as differs
  from public.user_agent_thread_dismissed held
  left join public.user_agent_comment_thread_dismissed own on own.comment_id = held.message_id and own.login = held.login
  union all
  select 2, 'earlier text', held.message_id, not exists (
    select from public.post_body_history own where own.comment_id = held.message_id and own.body = held.body)
  from public.post_body_history held where held.message_id is not null
  union all
  select 3, 'person named', held.message_id, not exists (
    select from public.item_person_mentions own where own.comment_id = held.message_id and own.login = held.login)
  from public.item_person_mentions held where held.message_id is not null
  union all
  select 4, 'question of a rewrite', held.question_message, held.question_comment is distinct from held.question_message
  from public.ask_rewrites held join public.messages sent on sent.id = held.question_message and sent.created_at >= held.started_at
), judged as (
  select place, reason, array_agg(distinct message_id) filter (where differs) as ids
  from (select * from rows_of_messages union all values (1, 'dismissal', null::uuid, false), (2, 'earlier text', null, false),
    (3, 'person named', null, false), (4, 'question of a rewrite', null, false)) every_reason
  group by place, reason
)
select line.name, line.value
from judged cross join lateral (
  select 'differences, ' || judged.reason as name, coalesce(cardinality(judged.ids), 0)::text as value, 0 as part
  union all
  select 'difference, ' || judged.reason, unnest(judged.ids)::text, 1
) line
order by judged.place, line.part, line.value;

with replies as (
  select sent.id, sent.replies_to_block as meant, post.replies_to_block as named, post.deleted_at is not null as gone,
    split_part(split_part(sent.replies_to_block, '#', 1), '/', 2) as above
  from public.messages sent join public.comments post on post.id = sent.id
  where sent.replies_to_block is not null or post.replies_to_block is not null
), judged as (
  select reply.id, case
      when reply.meant like 'message/_%#_%' is not true or reply.named is null then reply.named is distinct from regexp_replace(reply.meant, '^message/', 'comment/')
      when split_part(reply.named, '#', 1) <> 'comment/' || reply.above then true
      when reply.gone or post.deleted_at is not null then false
      when meant.node_id is null then split_part(reply.named, '#', 2) <> split_part(reply.meant, '#', 2)
      when post.edited_at is not distinct from sent.edited_at or texts.point is null and not texts.ever then named.text_sha256 is distinct from meant.text_sha256
      else texts.point is not null and texts.at_point is distinct from meant.text_sha256
    end as differs
  from replies reply
  left join public.comments post on post.id::text = reply.above
  left join public.messages sent on sent.id = post.id
  left join public.message_blocks meant on meant.node_id = reply.meant
  left join public.comment_blocks named on named.node_id = reply.named
  left join lateral (
    with held as (
      select block_id, revision, encode(sha256(convert_to(replace(text, E'\r\n', E'\n'), 'UTF8')), 'hex') as sum
      from public.comment_block_texts where comment_id = post.id
    ), points as (
      select max(revised.revision) as point
      from (select distinct revision from held) revised
      where (select array_agg(stood.sum order by stood.sum) from (
          select distinct on (block_id) sum from held where revision <= revised.revision order by block_id, revision desc) stood where stood.sum is not null)
        is not distinct from (select array_agg(text_sha256 order by text_sha256) from public.message_blocks where message_id = post.id and position is not null)
    )
    select points.point, exists (select from held where block_id = split_part(reply.named, '#', 2) and sum = meant.text_sha256) as ever, (
      select sum from held where block_id = split_part(reply.named, '#', 2) and revision <= points.point and sum is not null order by revision desc limit 1) as at_point
    from points
  ) texts on post.edited_at is distinct from sent.edited_at
), found as (
  select array_agg(id) filter (where differs) as ids from judged
)
select 'differences, paragraph' as name, coalesce(cardinality(ids), 0)::text as value from found
union all
select 'difference, paragraph', unnest(ids)::text from found;

with login as (
  select has_column_privilege('public.message_send_request_keys', 'send_request_key', 'select')
    and has_column_privilege('public.comment_send_request_keys', 'send_request_key', 'select') as sees
), found as (
  select array_agg(other.id) as ids
  from login cross join lateral xmltable('/table/row' passing query_to_xml(case when login.sees
    then 'select held.message_id as id from public.message_send_request_keys held
      left join public.comment_send_request_keys own on own.comment_id = held.message_id
      where own.send_request_key is distinct from held.send_request_key'
    else 'select where false' end, false, false, '') columns id text) other
)
select 'differences, send request key' as name, case when sees then coalesce(cardinality(ids), 0)::text else 'not seen' end as value from login cross join found
union all
select 'difference, send request key', unnest(ids) from found;

with login as (
  select not row_security_active('public.going_request_posts') or not exists (
      select from pg_policy policy cross join unnest(policy.polroles) role
      where policy.polrelid = 'public.going_request_posts'::regclass and policy.polname = 'dispatch_read_logins_evidence'
        and pg_has_role(current_user, role, 'usage'))
    or coalesce(pg_has_role(current_user, to_regrole('dispatch_dump_reader')::oid, 'usage'), false) as sees
), found as (
  select array_agg(distinct held.message_id) filter (where not exists (
    select from public.going_request_posts own where own.comment_id = held.message_id and own.request_id = held.request_id)) as ids
  from public.going_request_posts held where held.message_id is not null
)
select 'differences, going request' as name, case when sees then coalesce(cardinality(ids), 0)::text else 'not seen' end as value from login cross join found
union all
select 'difference, going request', unnest(ids)::text from login cross join found where sees;

select 'compared' as name, clock_timestamp()::text as value;

select 'build of a live process' as name, coalesce(nullif(commit, ''), 'none') as value
from public.server_processes where heartbeat_at > now() - interval '15 seconds'
order by started_at, instance;

select 'message events not published' as name, count(*)::text as value
from public.event_delivery where published_at is null and (payload ->> 'pending') is distinct from 'true' and type like 'message.%'
union all
select 'block texts owed', count(*)::text from public.comment_block_texts_owed
union all
select 'copy of the messages done', case when coalesce((select done from public.moved_posts_copy), false) then 'yes' else 'no' end;

select 'facts copied, by build' as name, build as value from public.release_pass_receipts where pass = 'moved-post-writers-copy'
union all
select 'facts copied, by build', 'none' where not exists (select from public.release_pass_receipts where pass = 'moved-post-writers-copy');

select line.name, line.value
from public.key_fills fill cross join lateral (values
  (1, fill.table_name || ' started', coalesce(fill.started_at::text, 'none')),
  (2, fill.table_name || ' done', coalesce(fill.done_at::text, 'none'))
) line (place, name, value)
union all
select 'moved_post_writers', 'none' where not exists (select from public.key_fills where table_name = 'moved_post_writers')
union all
select 'key fill paused', case when paused then 'yes' else 'no' end from public.key_fill_control
union all
select 'key fill watched until', coalesce(watched_until::text, 'none') from public.key_fill_control;

with written as (
  select array_agg(id) as ids from public.messages where author ->> 'kind' = 'system' and author ->> 'id' = 'dispatch-outbox'
)
select 'messages by dispatch-outbox' as name, coalesce(cardinality(ids), 0)::text as value from written
union all
select 'message by dispatch-outbox', unnest(ids)::text from written;

with nodes as (
  select post.id, post.direct_session_id ~ space.held or post.direct_session_id = '' or coalesce(case
      when author.who ->> 'kind' = 'user' and author.who ->> 'id' <> '' then regexp_replace(author.who ->> 'id', space.around, '', 'g')
      when author.who ->> 'kind' = 'session' and author.who ->> 'id' <> '' then author.who ->> 'id'
      else regexp_replace(author.who ->> 'owner', space.around, '', 'g')
    end ~ space.held, false) as refused
  from public.comments post
  join public.graph_nodes node on node.kind = post.node_kind and node.id = post.node_address and node.project_key is null and node.parties is null
  left join public.comments head on head.id = post.reply_to
  cross join lateral (select coalesce(head.author, post.author) as who) author
  cross join (select '[' || blank || ']' as held, '^[' || blank || ']+|[' || blank || ']+$' as around
    from (values ('\u0009-\u000d\u0020\u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000')) white (blank)) space
  where post.direct_session_id is not null
), listed as (
  select array_agg(id) filter (where not refused) as missing, array_agg(id) filter (where refused) as refused from nodes
)
select 'nodes without people' as name, coalesce(cardinality(missing), 0)::text as value from listed
union all
select 'node without people', unnest(missing)::text from listed
union all
select 'nodes that refuse their people', coalesce(cardinality(refused), 0)::text from listed
union all
select 'node that refuses its people', unnest(refused)::text from listed;

select 'ended' as name, clock_timestamp()::text as value;
