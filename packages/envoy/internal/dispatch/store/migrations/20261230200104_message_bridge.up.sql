-- 20261230200104_message_bridge.up.sql
--
-- The bridge between the two records of a plain text while a build that writes messages runs beside
-- this release or after it: every function and trigger that knows both a message and its comment.
--
-- From the message to the comment. message_comments_make makes the comments of messages, for the
-- copy (store.CopyMovedPosts), a batch at a time, and for a write of a message that has none yet.
-- A session's answer keeps messages.target in comments.answer_target, even with no delivery.
-- This target is neither a mention nor a request to deliver.
-- After that a trigger carries the act, and only what the statement changed:
--
--   an edit       puts the comment's own text in its history and takes the message's new text.
--   a delete      clears the comment's text wherever it is stored.
--   an attempt    is the comment's attempt with the same number at the message's target. Its state
--                 follows the message's, but an answer the comment's attempt has stays, and with it
--                 the attempt's state and error. The first outcome of a command that either side
--                 writes stays on both.
--   a dismissal   crosses where the older page showed each answer of the conversation, and never
--                 moves a later one back.
--   a person named on the message, the key of a send, the source of a side question and the question
--                 of a rewrite name the comment where they name the message.
--
-- The message's blocks, references and owed marks cross only when its comment is made. A new
-- message has none but the marks its insert owes, and an edit changes the comment's body, so the
-- comment's own triggers owe its index. This release and the one before it write that index from the
-- comment's text.
--
-- A new message's comment owes its embedding windows at once, as a new comment does. The comment of
-- an older message owes none: the moved posts' tick marks those a small group at a time, so their
-- windows never hold back the text written now (docs.ReconcileMovedPosts). A delete removes the other
-- side's windows and the texts that wait in embedding_queue, from which the embedder would store them
-- again. It takes the owner's search upkeep slot before its windows, as every writer of windows does
-- (refs.queueWindowsBounded). A release before this one can delete a message and know nothing of
-- embedding_queue, so the message's trigger takes the message's own texts out of it, also where the
-- message has no comment yet.
--
-- From the comment to the message go two things: a delete, and an attempt at the message's own
-- target with its state, its take and its withdrawal. So the release before shows no deleted text,
-- and an attempt has one number whichever build opens it: where both open one at once, the unique
-- key refuses the later writer, which wrote nothing.
--
-- Order. The migration comes after every one its functions and triggers need: the guards of the
-- triggers a made comment fires (20261230200021, 20261230200022) and the rule that a comment with no
-- issue and no document owes no window (20261230200031). It comes before the copy's record
-- (20261230200110), so the copy reads what each write before a trigger left.
--
-- Locks. A write that began before a trigger stands fires none, so the migration first takes every
-- table it puts a trigger on in SHARE ROW EXCLUSIVE, which waits for each open write of them. The
-- copy runs after it and reads what those writes left. It keeps the tables it has while it waits for
-- the next one, and lock_timeout counts anew for each, so it bounds all its waits together: half a
-- second, which is how long one try can hold up a save. That is shorter than deadlock_timeout, so the
-- migration gives up first where a writer holds one table and waits for another, having applied
-- nothing, and the runner tries it again (pgmigrate.RetryLockTimeouts).
--
-- A message with no issue that names no session has no place among the comments, each of which has an
-- issue, a document or a session (20261230170000). No build writes one, so the migration counts them
-- and refuses to go on where one stands, before it makes anything. It counts under the lock on
-- messages: a row that commits before the lock is counted, and a later one fires the triggers, whose
-- comment the owner check refuses.
--
-- dispatch.mirroring, transaction-local, is on while the bridge writes an attempt, so its twin's
-- trigger writes nothing back, and while it makes a comment, so the comment's triggers owe nothing
-- (20261230200021) and count no reply again (20261230200022).
--
-- Each trigger function runs as its owner: the role a request runs as may write a message and has no
-- right on the queues and the marks that the comment's writes reach. PUBLIC may execute none.
--
-- A trigger on an update names the columns its function reads. The row security's propagation and
-- its fill write a row's project keys alone, in up to every row of these tables, and such a write
-- runs none of the bridge. The fill also names the author of an older attempt's error, which both
-- attempts' triggers read. It fills each of the two tables from the receipts and stops itself where a
-- batch changes another table, so an attempt that it writes (dispatch.key_fill) does not cross.
--
-- The release before this one writes both tables without knowing the bridge. Rolling back past it is
-- an image rollback alone.
set local lock_timeout = '500ms';

do $$
declare
  v_end constant timestamptz := clock_timestamp() + interval '500 milliseconds';
  v_left integer;
begin
  for v_table in 1..10 loop
    v_left := ceil(1000 * extract(epoch from v_end - clock_timestamp()));
    if v_left < 1 then
      raise exception using errcode = 'lock_not_available',
        message = '20261230200104 did not get its ten tables within 500 ms and changed nothing';
    end if;
    perform set_config('lock_timeout', v_left || 'ms', true);
    case v_table
      when 1 then lock table public.messages in share row exclusive mode;
      when 2 then lock table public.message_deliveries in share row exclusive mode;
      when 3 then lock table public.post_body_history in share row exclusive mode;
      when 4 then lock table public.item_person_mentions in share row exclusive mode;
      when 5 then lock table public.user_agent_thread_dismissed in share row exclusive mode;
      when 6 then lock table public.message_send_request_keys in share row exclusive mode;
      when 7 then lock table public.going_request_posts in share row exclusive mode;
      when 8 then lock table public.ask_rewrites in share row exclusive mode;
      when 9 then lock table public.comments in share row exclusive mode;
      when 10 then lock table public.comment_deliveries in share row exclusive mode;
    end case;
  end loop;
end;
$$;
set local lock_timeout = '500ms';

do $$
declare
  v_count bigint;
begin
  select count(*) into v_count from public.messages
  where issue_key is null and target not like 'session:_%';
  if v_count > 0 then
    raise exception using errcode = 'check_violation', message = format(
      '20261230200104 refuses: %s message(s) have no issue, and their target names no session. Each comment has an '
      'issue, a document or a session, so no comment can be made of them. This migration changed nothing, and the '
      'release before this one can go on. To list them: select id, target, created_at from messages where issue_key '
      'is null and target not like ''session:_%%''. Give each one an issue or a target of the form session:<id>, '
      'then run the migrations again.', v_count);
  end if;
end;
$$;

create table comment_block_texts_owed (
  comment_id uuid not null references comments (id) on delete cascade,
  revision bigint not null,
  body_sha256 text not null,
  blocks jsonb not null,
  primary key (comment_id, revision)
);

create function message_bridge_enter() returns text language plpgsql as $$
declare
  v_saved text := coalesce(pg_catalog.current_setting('dispatch.mirroring', true), '');
begin
  perform pg_catalog.set_config('dispatch.mirroring', 'on', true);
  return v_saved;
end;
$$;
revoke execute on function public.message_bridge_enter() from public;

create function message_thread_head(p_message uuid) returns uuid language plpgsql stable as $$
declare
  v_head uuid := p_message;
  v_parent uuid;
begin
  loop
    select in_reply_to into v_parent from public.messages where id = v_head;
    if v_parent is null then
      return v_head;
    end if;
    v_head := v_parent;
  end loop;
end;
$$;
revoke execute on function public.message_thread_head(uuid) from public;

create or replace function user_threads_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.issue_key is null then
    return null;
  end if;
  perform public.user_threads_record(
    public.message_thread_head(new.id), 'message', new.author->>'kind', new.author->>'id',
    new.created_at, new.id, true, new.issue_key, null
  );
  return null;
end;
$$;

create function message_thread_session(p_head uuid) returns text language sql stable as $$
  select case when h.issue_key is null and h.target like 'session:_%' then substring(h.target from 9) end
  from public.messages h where h.id = p_head
$$;
revoke execute on function public.message_thread_session(uuid) from public;

create function message_retry_mention_added(p_id uuid, p_attempted timestamptz) returns timestamptz language sql stable as $$
  select p_attempted from public.comments c
  where c.id = p_id and c.answer_target is not null and c.created_at < p_attempted
$$;
revoke execute on function public.message_retry_mention_added(uuid, timestamptz) from public;

create function message_comments_make(p_ids uuid[]) returns void language plpgsql as $$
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
  insert into public.user_agent_comment_thread_dismissed (comment_id, login, dismissed_at)
  select d.message_id, d.login, d.dismissed_at from public.user_agent_thread_dismissed d where d.message_id = any (v_ids)
  on conflict (comment_id, login) do nothing;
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
revoke execute on function public.message_comments_make(uuid[]) from public;

create function message_comment_delete(p_comment uuid, p_at timestamptz, p_by jsonb) returns void language plpgsql as $$
begin
  update public.comments set body = '', suggestion = null, deleted_at = p_at, deleted_by = p_by
  where id = p_comment and deleted_at is null;
  if not found then
    return;
  end if;
  update public.comment_blocks set excerpt = '' where comment_id = p_comment and excerpt <> '';
  update public.comment_block_texts set text = null where comment_id = p_comment and text is not null;
  delete from public.comment_block_texts_owed where comment_id = p_comment;
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot('comment_block', 'comment/' || p_comment)]);
  delete from public.embeddings where kind = 'comment_block' and pg_catalog.split_part(id, '#', 1) = 'comment/' || p_comment;
  delete from public.embedding_queue where kind = 'comment_block' and pg_catalog.split_part(id, '#', 1) = 'comment/' || p_comment;
  delete from public.embedding_window_states where kind = 'comment_block' and owner_key = 'comment/' || p_comment;
  update public.comment_block_state set windows_owed_at = null where comment_id = p_comment and windows_owed_at is not null;
  delete from public.refs where from_kind = 'comment' and from_id = p_comment::text;
end;
$$;
revoke execute on function public.message_comment_delete(uuid, timestamptz, jsonb) from public;

create function comment_message_delete(p_message uuid, p_at timestamptz, p_by jsonb) returns void language plpgsql as $$
begin
  insert into public.post_body_history (message_id, body, edited_by, edited_at)
  select m.id, m.body, p_by, p_at from public.messages m where m.id = p_message and m.deleted_at is null;
  update public.messages set body = '', deleted_at = p_at, deleted_by = p_by where id = p_message and deleted_at is null;
  if not found then
    return;
  end if;
  update public.message_blocks set excerpt = '' where message_id = p_message and excerpt <> '';
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot('message_block', 'message/' || p_message)]);
  delete from public.embeddings where kind = 'message_block' and pg_catalog.split_part(id, '#', 1) = 'message/' || p_message;
  delete from public.embedding_queue where kind = 'message_block' and pg_catalog.split_part(id, '#', 1) = 'message/' || p_message;
  delete from public.embedding_window_states where kind = 'message_block' and owner_key = 'message/' || p_message;
  update public.message_block_state set windows_owed_at = null where message_id = p_message and windows_owed_at is not null;
  delete from public.refs where from_kind = 'message' and from_id = p_message::text;
end;
$$;
revoke execute on function public.comment_message_delete(uuid, timestamptz, jsonb) from public;

create function write_comment_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.message_comments_make(array[new.id]);
  if tg_op = 'INSERT' then
    if new.issue_key is not null then
      update public.comment_block_state set windows_owed_at = pg_catalog.now() where comment_id = new.id;
    end if;
    if new.issue_key is null and new.in_reply_to is not null and new.author->>'kind' = 'session' then
      delete from public.user_agent_comment_thread_dismissed where comment_id = public.message_thread_head(new.id);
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
revoke execute on function public.write_comment_of_message() from public;
create trigger write_comment_of_message after insert or update of body, edited_at, deleted_at, deleted_by on messages
  for each row execute function write_comment_of_message();

create function write_comment_history_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.message_comments_make(array[new.message_id]);
  insert into public.post_body_history (comment_id, body, edited_by, edited_at)
  select c.id, c.body, new.edited_by, new.edited_at from public.comments c
  where c.id = new.message_id and c.deleted_at is null
    and not exists (select from public.post_body_history h
                    where h.comment_id = c.id and h.edited_at = new.edited_at and h.edited_by = new.edited_by);
  return null;
end;
$$;
revoke execute on function public.write_comment_history_of_message() from public;
create trigger write_comment_history_of_message after insert on post_body_history
  for each row when (new.message_id is not null) execute function write_comment_history_of_message();

create function write_comment_person_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.message_comments_make(array[new.message_id]);
  insert into public.item_person_mentions (comment_id, login, writer)
  select c.id, new.login, new.writer from public.comments c where c.id = new.message_id
  on conflict (comment_id, login) where comment_id is not null do nothing;
  return null;
end;
$$;
revoke execute on function public.write_comment_person_of_message() from public;
create trigger write_comment_person_of_message after insert on item_person_mentions
  for each row when (new.message_id is not null) execute function write_comment_person_of_message();

create function write_comment_attempt_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_target text;
  v_saved text;
  v_made boolean;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' or pg_catalog.current_setting('dispatch.key_fill', true) <> '' then
    return null;
  end if;
  v_made := not exists (select from public.comments where id = new.message_id);
  perform public.message_comments_make(array[new.message_id, new.reply_id]);
  select target into v_target from public.messages where id = new.message_id;
  if v_target is null then
    return null;
  end if;
  v_saved := public.message_bridge_enter();
  if tg_op = 'INSERT' and not (v_made and exists (
    select from public.comment_deliveries where comment_id = new.message_id and target = v_target and attempt = new.attempt)) then
    insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
    values (new.message_id, v_target, new.delivery, case when v_target like 'session:%' then substring(v_target from 9) end,
            public.message_retry_mention_added(new.message_id, new.created_at))
    on conflict (comment_id, target) do nothing;
    insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error,
                                           error_author, reply_id, created_at, claimed_at, duplicate, requested_by, accepted_at,
                                           accepted_as, urgency, connected_only, withdrawn_at, command_outcome, command_outcome_at,
                                           queues_unknown_session)
    values (new.message_id, v_target, new.attempt, new.delivery, nullif(new.session_id, ''), new.envelope_id, new.state, new.error,
            new.error_author, new.reply_id, new.created_at, new.claimed_at, new.duplicate, new.requested_by, new.accepted_at,
            new.accepted_as, new.urgency, new.connected_only, new.withdrawn_at, new.command_outcome, new.command_outcome_at, true);
  elsif tg_op = 'UPDATE' then
    update public.comment_deliveries c set
      delivery = case when new.delivery is distinct from old.delivery then new.delivery else c.delivery end,
      session_id = case when new.session_id is distinct from old.session_id then nullif(new.session_id, '') else c.session_id end,
      envelope_id = case when new.envelope_id is distinct from old.envelope_id then new.envelope_id else c.envelope_id end,
      state = case when c.reply_id is null and new.state is distinct from old.state then new.state else c.state end,
      error = case when c.reply_id is null and new.error is distinct from old.error then new.error else c.error end,
      error_author = case when c.reply_id is null and new.error_author is distinct from old.error_author then new.error_author
                          else c.error_author end,
      reply_id = coalesce(c.reply_id, new.reply_id),
      claimed_at = case when new.claimed_at is distinct from old.claimed_at then new.claimed_at else c.claimed_at end,
      duplicate = case when new.duplicate is distinct from old.duplicate then new.duplicate else c.duplicate end,
      requested_by = case when new.requested_by is distinct from old.requested_by then new.requested_by else c.requested_by end,
      accepted_at = case when new.accepted_at is distinct from old.accepted_at then new.accepted_at else c.accepted_at end,
      accepted_as = case when new.accepted_as is distinct from old.accepted_as then new.accepted_as else c.accepted_as end,
      urgency = case when new.urgency is distinct from old.urgency then new.urgency else c.urgency end,
      connected_only = case when new.connected_only is distinct from old.connected_only then new.connected_only else c.connected_only end,
      withdrawn_at = case when new.withdrawn_at is distinct from old.withdrawn_at then new.withdrawn_at else c.withdrawn_at end,
      command_outcome = coalesce(c.command_outcome, new.command_outcome),
      command_outcome_at = case when c.command_outcome is null then new.command_outcome_at else c.command_outcome_at end
    where c.comment_id = new.message_id and c.target = v_target and c.attempt = new.attempt;
  end if;
  perform pg_catalog.set_config('dispatch.mirroring', v_saved, true);
  if new.accepted_at is not null then
    insert into public.comment_acceptances (comment_id) values (new.message_id) on conflict (comment_id) do nothing;
  end if;
  return null;
end;
$$;
revoke execute on function public.write_comment_attempt_of_message() from public;
create trigger write_comment_attempt_of_message after insert or update of
    delivery, session_id, envelope_id, state, error, error_author, reply_id,
    claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency, connected_only, withdrawn_at,
    command_outcome, command_outcome_at
  on message_deliveries
  for each row execute function write_comment_attempt_of_message();

create function write_message_attempt_of_comment() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_saved text;
  v_reply uuid;
  v_session text := coalesce(new.session_id, case when new.target like 'session:%' then pg_catalog.substr(new.target, 9) end, '');
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' or pg_catalog.current_setting('dispatch.key_fill', true) <> ''
     or not exists (select from public.messages m where m.id = new.comment_id and m.target = new.target) then
    return null;
  end if;
  select id into v_reply from public.messages where id = new.reply_id;
  v_saved := public.message_bridge_enter();
  if tg_op = 'INSERT' then
    insert into public.message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, error, error_author,
                                           reply_id, created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as,
                                           urgency, connected_only, withdrawn_at, command_outcome, command_outcome_at)
    values (new.comment_id, new.attempt, new.delivery, v_session, new.envelope_id, new.state, new.error, new.error_author,
            v_reply, new.created_at, new.claimed_at, new.duplicate, new.requested_by, new.accepted_at, new.accepted_as, new.urgency,
            new.connected_only, new.withdrawn_at, new.command_outcome, new.command_outcome_at);
  else
    update public.message_deliveries m set
      delivery = new.delivery, session_id = v_session, envelope_id = new.envelope_id, state = new.state,
      error = new.error, error_author = new.error_author, reply_id = coalesce(m.reply_id, v_reply),
      claimed_at = new.claimed_at, duplicate = new.duplicate,
      requested_by = new.requested_by, accepted_at = new.accepted_at, accepted_as = new.accepted_as, urgency = new.urgency,
      connected_only = new.connected_only, withdrawn_at = new.withdrawn_at,
      command_outcome = coalesce(m.command_outcome, new.command_outcome),
      command_outcome_at = case when m.command_outcome is null then new.command_outcome_at else m.command_outcome_at end
    where m.message_id = new.comment_id and m.attempt = new.attempt;
  end if;
  perform pg_catalog.set_config('dispatch.mirroring', v_saved, true);
  return null;
end;
$$;
revoke execute on function public.write_message_attempt_of_comment() from public;
create trigger write_message_attempt_of_comment after insert or update of
    delivery, session_id, envelope_id, state, error, error_author, reply_id,
    claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency, connected_only, withdrawn_at,
    command_outcome, command_outcome_at
  on comment_deliveries
  for each row execute function write_message_attempt_of_comment();

create function delete_message_of_comment() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.comment_message_delete(new.id, new.deleted_at, new.deleted_by);
  return null;
end;
$$;
revoke execute on function public.delete_message_of_comment() from public;
create trigger delete_message_of_comment after update of deleted_at on comments
  for each row when (new.moved and new.deleted_at is not null and old.deleted_at is null)
  execute function delete_message_of_comment();

create function write_comment_dismissal_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    perform public.message_comments_make(array[old.message_id]);
    delete from public.user_agent_comment_thread_dismissed where comment_id = old.message_id and login = old.login;
    return null;
  end if;
  perform public.message_comments_make(array[new.message_id]);
  perform from public.comments where id = new.message_id for update;
  insert into public.user_agent_comment_thread_dismissed as held (comment_id, login, dismissed_at)
  select c.id, new.login, new.dismissed_at from public.comments c
  where c.id = new.message_id
    and (exists (select from public.user_agent_comment_thread_dismissed d where d.comment_id = c.id and d.login = new.login)
         or not exists (select from public.comments r
                        where r.reply_to = c.id and r.author->>'kind' = 'session'
                          and not exists (select from public.messages m where m.id = r.id)))
  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
    where held.dismissed_at < excluded.dismissed_at;
  return null;
end;
$$;
revoke execute on function public.write_comment_dismissal_of_message() from public;
create trigger write_comment_dismissal_of_message
  after insert or update of login, message_id, dismissed_at or delete on user_agent_thread_dismissed
  for each row execute function write_comment_dismissal_of_message();

create function write_comment_send_key_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.message_comments_make(array[new.message_id]);
  insert into public.comment_send_request_keys (comment_id, send_request_key)
  select c.id, new.send_request_key from public.comments c where c.id = new.message_id
  on conflict (comment_id) do update set send_request_key = excluded.send_request_key;
  return null;
end;
$$;
revoke execute on function public.write_comment_send_key_of_message() from public;
create trigger write_comment_send_key_of_message
  after insert or update of message_id, send_request_key on message_send_request_keys
  for each row execute function write_comment_send_key_of_message();

create function write_comment_source_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.message_comments_make(array[new.message_id]);
  insert into public.going_request_posts (request_id, comment_id)
  select new.request_id, c.id from public.comments c where c.id = new.message_id;
  return null;
end;
$$;
revoke execute on function public.write_comment_source_of_message() from public;
create trigger write_comment_source_of_message after insert on going_request_posts
  for each row when (new.message_id is not null) execute function write_comment_source_of_message();

create function name_question_comment_of_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.message_comments_make(array[new.question_message]);
  new.question_comment := (select id from public.comments where id = new.question_message);
  return new;
end;
$$;
revoke execute on function public.name_question_comment_of_message() from public;
create trigger name_question_comment_of_message before insert or update of question_message on ask_rewrites
  for each row when (new.question_message is not null) execute function name_question_comment_of_message();
