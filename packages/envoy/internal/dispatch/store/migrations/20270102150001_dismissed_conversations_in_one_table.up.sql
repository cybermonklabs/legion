-- 20270102150001_dismissed_conversations_in_one_table.up.sql: nothing but the triggers that the next two files drop names
-- user_agent_comment_thread_dismissed and user_agent_thread_dismissed any more. user_threads holds a person's dismissal of
-- a conversation with an agent.
--
-- The file first stops at each dismissal that only an older table holds. user_agent_comment_thread_dismissed and
-- user_threads pass each write on to one another, so they hold the same. user_agent_thread_dismissed passes a dismissal on
-- and never its end, so its row can outlast the dismissal. Such a row has only to name a conversation that is there.
--
-- Then each function that names an older table is written again without it:
--   message_comments_make and write_comment_of_message make the comment of a message.
--   user_threads_conversation_replied, which was user_agent_comment_thread_dismissed_clear, runs when an agent replies. The
--     reply ends each dismissal of the conversation that may end (uncovered), and moves read_through back to before itself.
--
-- This file locks no table.
--
-- No .down.sql: the release before this one reads and writes user_threads alone.
do $$
declare
  v_lost bigint;
begin
  if exists (select from public.moved_posts_copy where not done) and exists (select from public.user_agent_thread_dismissed) then
    raise exception 'user_agent_thread_dismissed holds dismissals, and the copy of the messages into comments is not done. '
      'This migration changed nothing. Run dispatch migrate of the release before this one, then this one again.';
  end if;

  select count(*) into v_lost
  from (
    select comment_id as thread_id, login, dismissed_at, uncovered from public.user_agent_comment_thread_dismissed
  ) older
  full join (
    select thread_id, login, dismissed_at, uncovered from public.user_threads
    where agent_session_id is not null and dismissed_at is not null
  ) held using (thread_id, login)
  where (older.dismissed_at, older.uncovered) is distinct from (held.dismissed_at, held.uncovered);
  if v_lost > 0 then
    raise exception '% dismissed conversations differ between user_agent_comment_thread_dismissed and user_threads. '
      'This migration changed nothing. To list them: select * from user_agent_comment_thread_dismissed o full join user_threads h '
      'on h.login = o.login and h.thread_id = o.comment_id where (h.agent_session_id is not null and h.dismissed_at is not null '
      'or o.login is not null) and (o.dismissed_at, o.uncovered) is distinct from (h.dismissed_at, h.uncovered)', v_lost;
  end if;

  select count(*) into v_lost from public.user_agent_thread_dismissed older
  where not exists (select from public.comments root where root.id = older.message_id and root.direct_session_id is not null);
  if v_lost > 0 then
    raise exception '% dismissals of user_agent_thread_dismissed name no conversation with an agent. '
      'This migration changed nothing. To list them: select * from user_agent_thread_dismissed o where not exists '
      '(select from comments c where c.id = o.message_id and c.direct_session_id is not null)', v_lost;
  end if;
end
$$;

create or replace function public.message_comments_make(p_ids uuid[]) returns void language plpgsql as $$
declare
  v_ids uuid[];
  v_saved text;
begin
  with recursive need (id) as (
    select m.id from public.messages m
    where m.id = any (p_ids) and not exists (select from public.comments c where c.id = m.id)
    union
    select named.id from need n
    cross join lateral (
      select m.in_reply_to as id from public.messages m where m.id = n.id
      union all
      select d.reply_id from public.message_deliveries d where d.message_id = n.id
    ) named
    where named.id is not null and not exists (select from public.comments c where c.id = named.id)
  )
  select pg_catalog.array_agg(id) into v_ids from need;
  if v_ids is null then
    return;
  end if;
  v_saved := public.message_bridge_enter();
  with made as (
  insert into public.comments (id, issue_key, author, body, created_at, answers, reply_to, direct_session_id,
                               broadcast_id, broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by,
                               replies_to_quote, replies_to_occurrence, moved, answer_target)
  select m.id, m.issue_key, m.author, m.body, m.created_at, m.in_reply_to, nullif(h.head, m.id),
         public.message_thread_session(h.head), m.broadcast_id, m.broadcast_position,
         pg_catalog.regexp_replace(m.replies_to_block, '^message/', 'comment/'), m.edited_at, m.deleted_at, m.deleted_by,
         m.replies_to_quote, m.replies_to_occurrence, true,
         case when m.in_reply_to is not null and m.author->>'kind' = 'session' then m.target end
  from public.messages m cross join lateral (select public.message_thread_head(m.id) as head) h
  where m.id = any (v_ids)
  order by m.in_reply_to is not null, m.created_at, m.id
  on conflict (id) do nothing
  returning id)
  select pg_catalog.array_agg(id) into v_ids from made;
  insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
  select m.id, m.target, f.delivery, case when m.target like 'session:%' then substring(m.target from 9) end,
         public.message_retry_mention_added(m.id, f.created_at)
  from public.messages m
  cross join lateral (
    select d.delivery, d.created_at from public.message_deliveries d where d.message_id = m.id order by d.attempt limit 1) f
  where m.id = any (v_ids) and m.target is not null
  on conflict (comment_id, target) do nothing;
  insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error,
                                         error_author, reply_id, created_at, claimed_at, duplicate, requested_by, accepted_at,
                                         accepted_as, urgency, connected_only, withdrawn_at, command_outcome, command_outcome_at,
                                         queues_unknown_session)
  select d.message_id, m.target, d.attempt, d.delivery, nullif(d.session_id, ''), d.envelope_id, d.state, d.error,
         d.error_author, d.reply_id, d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at, d.accepted_as,
         d.urgency, d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at, true
  from public.message_deliveries d join public.messages m on m.id = d.message_id
  where d.message_id = any (v_ids) and m.target is not null
  on conflict (comment_id, target, attempt) do nothing;
  insert into public.comment_acceptances (comment_id)
  select distinct d.message_id from public.message_deliveries d where d.message_id = any (v_ids) and d.accepted_at is not null
  on conflict (comment_id) do nothing;
  insert into public.post_body_history (comment_id, body, edited_by, edited_at)
  select h.message_id, h.body, h.edited_by, h.edited_at from public.post_body_history h
  where h.message_id = any (v_ids) order by h.id;
  insert into public.comment_send_request_keys (comment_id, send_request_key)
  select k.message_id, k.send_request_key from public.message_send_request_keys k where k.message_id = any (v_ids)
  on conflict (comment_id) do nothing;
  insert into public.item_person_mentions (comment_id, login, writer)
  select p.message_id, p.login, p.writer from public.item_person_mentions p where p.message_id = any (v_ids)
  on conflict (comment_id, login) where comment_id is not null do nothing;
  insert into public.comment_block_state (comment_id, revision, next_block, body_sha256, owed_at)
  select m.id, case when s.body_sha256 is not null or b.last is not null then 1 else 0 end, 1 + coalesce(b.last, 0),
         s.body_sha256, s.owed_at
  from public.messages m
  join public.message_block_state s on s.message_id = m.id
  cross join lateral (select pg_catalog.max(substring(mb.block_id from '^b([0-9]+)$')::integer) as last
                      from public.message_blocks mb where mb.message_id = m.id) b
  where m.id = any (v_ids)
  on conflict (comment_id) do nothing;
  insert into public.comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
                                     changed_revision, changed_at, removed_at)
  select b.message_id, b.block_id, pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type,
         b.text_sha256, b.excerpt, b.created_at, b.made_at, 1, b.changed_at, b.removed_at
  from public.message_blocks b where b.message_id = any (v_ids)
  on conflict (comment_id, block_id) do nothing;
  insert into public.comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
  select m.id, 1, pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(m.body, 'UTF8')), 'hex'), l.blocks
  from public.messages m
  cross join lateral (
    select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object('block_id', b.block_id, 'text_sha256', b.text_sha256) order by b.block_id) as blocks
    from public.message_blocks b where b.message_id = m.id and b.removed_at is null) l
  where m.id = any (v_ids) and m.deleted_at is null and l.blocks is not null
  on conflict (comment_id, revision) do nothing;
  insert into public.comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
  select r.message_id, r.block_id, pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), r.to_kind, r.to_id, r.kind,
         r.created_at, r.source_seq
  from public.message_block_refs r join public.messages m on m.id = r.message_id and m.issue_key is not null
  where r.message_id = any (v_ids)
  on conflict (comment_id, block_id, to_kind, to_id, kind) do nothing;
  insert into public.refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
  select 'comment', r.from_id, r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text, r.excerpt_version
  from public.refs r join public.messages m on r.from_id = m.id::text and m.issue_key is not null
  where r.from_kind = 'message' and m.id = any (v_ids)
  on conflict (from_kind, from_id, to_kind, to_id) do nothing;
  insert into public.block_grammar_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.block_grammar_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_decisions_forms_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_decisions_forms_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_decisions_forms_seed_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_decisions_forms_seed_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_forms_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_forms_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_grammar_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_grammar_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_one_source_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_one_source_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_one_source_seed_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_one_source_seed_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_result_forms_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_result_forms_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  insert into public.refs_store_forms_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_store_forms_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
  perform pg_catalog.set_config('dispatch.mirroring', v_saved, true);
end;
$$;

create or replace function public.write_comment_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.message_comments_make(array[new.id]);
  if tg_op = 'INSERT' then
    if new.issue_key is not null then
      update public.comment_block_state set windows_owed_at = pg_catalog.now() where comment_id = new.id;
    end if;
  else
    if new.deleted_at is not null and old.deleted_at is null then
      perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot('comment_block', 'comment/' || new.id),
        public.search_upkeep_slot('message_block', 'message/' || new.id)]);
      delete from public.embedding_queue where kind = 'message_block' and pg_catalog.split_part(id, '#', 1) = 'message/' || new.id;
      perform public.message_comment_delete(new.id, new.deleted_at, new.deleted_by);
    elsif (new.body, new.edited_at) is distinct from (old.body, old.edited_at) then
      update public.comments set body = new.body, edited_at = new.edited_at where id = new.id and deleted_at is null;
    end if;
  end if;
  return null;
end;
$$;


alter function public.user_agent_comment_thread_dismissed_clear() rename to user_threads_conversation_replied;
create or replace function public.user_threads_conversation_replied() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_root uuid := new.reply_to;
  v_parent uuid;
  v_depth integer := 0;
begin
  select reply_to into v_parent from public.comments where id = v_root;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select reply_to into v_parent from public.comments where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform 1 from public.comments where id = v_root for key share;
  if not public.dispatch_privacy_active() then
    update public.user_threads held set dismissed_at = null, uncovered = null
    where held.thread_id = v_root and held.agent_session_id is not null and held.dismissed_at is not null
      and not exists (select from public.people p where p.email = held.login and p.member_kind = 'restricted');
  end if;
  update public.user_threads set uncovered = array_append(uncovered, new.id)
  where thread_id = v_root and agent_session_id is not null and dismissed_at is not null;
  update public.user_threads set read_through = new.created_at - interval '1 microsecond'
  where thread_id = v_root and agent_session_id is not null and read_through >= new.created_at;
  return null;
end;
$$;
