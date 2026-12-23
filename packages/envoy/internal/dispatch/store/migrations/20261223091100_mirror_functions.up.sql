-- 20261223091100_mirror_functions.up.sql
--
-- The functions the mirror triggers of this release run, and the queue of the block texts a carried
-- index owes. A moved post is a post on both sides: a message of the release before this one and
-- the comment of the same id (comments.moved), or a reply this release writes in such a post's
-- thread. While a build that reads messages and a build that reads comments serve one database,
-- each write of a moved post on either side reaches the other side in the writer's transaction, by
-- the pairs storetest.MovedPairs names. The triggers that call these functions come in the
-- migrations after this one, one table to a migration, each committed before the copy, which comes
-- after them all; every function is made here, before any trigger, so a write a trigger mirrors in
-- the window between two of those migrations never calls a function that does not exist yet.
--
-- The arm. Every function that writes the comment side from the message side, the two windows
-- functions of 20261223091134 and 20261223091135 among them, reads the gate (mirror_armed) before
-- it writes a twin and before any return for an owner that has no comment. The gate reads
-- mirror_carry_armed plainly: armed, the function carries, and takes no advisory lock and no
-- locking read. Unarmed, it takes the arm's key, the advisory lock (x'41524d44'::int, 0) ('ARMD'),
-- shared, and reads the row again in a statement of its own: armed by then, it carries; still
-- unarmed, it writes no twin, and its writer's transaction holds the shared key until it ends. This
-- migration leaves the row unarmed, and the arm (20261223091136), after every mirror trigger
-- migration and just before the copy, takes the key alone under its lock_timeout and then arms
-- the row: it commits only after every transaction that wrote while unarmed, a shared request
-- made while it waits queues behind it, and the copy's snapshot holds every write the mirror
-- skipped. A trigger of a message-side table carries a message the copy has not reached whole and
-- so makes its twin, and fifteen of them carry their own table's comment-side rows too, so no
-- order of the one-table migrations could put every comment-side direction before the first twin;
-- with the arm, a write of a twin's comment side finds every trigger standing. Until the arm no
-- comment is marked moved, so the comment-side functions find nothing to carry either. Every base
-- write that fires a message-side trigger runs at READ COMMITTED, so the second read sees the
-- arm's commit; a repeatable-read snapshot taken before the arm would read it unarmed and skip the
-- carry.
--
-- The echo guard. A trigger function returns at once while the transaction-local setting
-- dispatch.mirroring is 'on'; otherwise it saves the setting (mirror_enter), sets it 'on', applies
-- the write to the other side and sets back the value it saved (mirror_leave). Pair functions
-- nest, through a carry or a trigger a mirrored write fires, and an inner clear would unguard the
-- outer function's later writes, so a function never clears the setting. A write the mirror makes
-- fires no further mirror, also in a pair of rows of one table, and later statements of the
-- transaction owe as usual. The copy runs under the same setting.
--
-- One echo. Each function writes the other side by the pair's key and only where a mapped column
-- differs, an update whose `where` compares the columns `is distinct from`, and an insert where
-- the twin is missing, so a mirrored write that changes nothing writes nothing and fires no other
-- trigger. Each function reads the row it mirrors again by its key rather than the trigger's
-- record, so the twin takes the row as it stands when the trigger fires, and the delete of a row
-- is the delete of its twin.
--
-- Carrying whole. A base write to a message the copy has not reached, and a mirrored row that
-- names a post the copy has not reached (in_reply_to, a delivery's reply, a history row), carries
-- that message whole first (mirror_carry_message: the row, its attempts and every side record of
-- every pair), so no comment-side foreign key fails and the post's twin is whole; a message the
-- transaction itself inserted (created_at, now()'s default, is the transaction's start) can have no
-- side record written before it, so its carry reads no table that holds no index on the message.
-- A comment that answers or replies in a moved thread is itself marked moved at its insert
-- (comments_moved_mark), and the trigger of the first of its rows to fire carries it whole to the
-- message side (mirror_carry_comment), whatever order its triggers fire in. A comment that starts a
-- new conversation is unmarked, and no function writes a message side for it.
--
-- The columns of a pair. A comment carried from a message takes reply_to as the head of its
-- thread and answers as its parent (mirror_thread_head), its owner session (direct_session_id)
-- from the head's target, or for a head to a role with no issue from the first session an attempt
-- reached (mirror_message_owner), and carried_role from a head with no issue whose target names no
-- session: role:<name>, or a target of another form, which the base never writes but its check
-- admits, so that no stored message is left uncarried (the comments check admits carried_role with
-- no owner); an answer, which the base stores with its parent's target, takes its head's owner and
-- carried_role. A mirrored
-- reply takes as its message target session:<direct_session_id> where it has no issue, and on an
-- issue its one mention of a session or a role, or none where it has several
-- (mirror_comment_target). The owner moves once, to the first session written onto an attempt of
-- the head, for the head and the answers under it, and each move is a comment_owner_moves row for
-- the graph census's comment pass (mirror_move_owner), since a trigger writes no graph node.
--
-- The block columns the comment side alone has take the values the comment side's own index
-- gives. A carried index's first change of a block or of the body's sum in a transaction bumps
-- comment_block_state.revision once and records it in dispatch.carried_revisions, a JSON map of
-- post id to revision, which the later block rows and the state row of that transaction read
-- (mirror_carried_revision); a write that changes only the owed marks bumps none. A new, changed
-- or restored block takes that revision as its changed_revision and an unchanged one keeps its
-- own; next_block is at least one past the highest block number the post holds; a block carried to
-- the message side takes made_at = coalesce(made_at, changed_at). Since SQL cannot split a body as
-- itemblocks.Split does, each revision a carried index makes of a post not deleted queues a row of
-- comment_block_texts_owed: the body's sum at the revision and the blocks it changed or removed
-- (block_id, and text_sha256, null for a removed one), which release 1's texts arm drains into
-- comment_block_texts. A base delete clears the recorded texts as refs.TombstoneItem does and
-- deletes the queued revisions, so no revision is left to record the deleted text at.
-- dispatch.carried_inserted lists the comments whose message side this transaction inserted: a
-- mention written in that transaction, and on a reply that has its comment.created event, decides
-- the reply's message target again, while a post carried from a message keeps the target its
-- message holds.
-- A post with no issue has its block mentions and its own references on the comment side alone, as
-- its reference queues are: the base's index of a message with no issue records none, and would
-- delete any it found.
--
-- These functions, and every other function this release's migrations create or replace, name
-- each table, function and type of schema public with its schema, and each catalog function with
-- pg_catalog: a trigger runs under its writer's search_path, which a data-only restore sets empty
-- (pg_dump's set_config), and resolves no other name there. coalesce, nullif, greatest,
-- substring(… from …) and position(… in …) are SQL forms, not functions, and take no schema.
--
-- `create table comment_block_texts_owed`, whose foreign key names comments, takes SHARE ROW
-- EXCLUSIVE on comments for the moment of the catalog write; `create table mirror_carry_armed` and
-- `create function` take no lock on any table that stands. Half a second, shorter than
-- deadlock_timeout, makes this migration give up first with 55P03, having applied nothing, and the
-- runner tries it again within its retry budget (internal/pgmigrate/doc.go). The release before
-- this one calls none of these functions. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table comment_block_texts_owed (
  comment_id uuid not null references comments (id) on delete cascade,
  revision integer not null,
  body_sha256 text not null,
  blocks jsonb not null,
  primary key (comment_id, revision)
);

create table mirror_carry_armed (
  id boolean primary key default true check (id),
  armed boolean not null
);
insert into mirror_carry_armed (armed) values (false);

-- Volatile, so its second read takes a snapshot of its own, after the key.
create function mirror_armed() returns boolean language plpgsql as $$
begin
  if (select armed from public.mirror_carry_armed) then
    return true;
  end if;
  perform pg_catalog.pg_advisory_xact_lock_shared(x'41524d44'::int, 0);
  return (select armed from public.mirror_carry_armed);
end;
$$;

create function mirror_enter() returns text language plpgsql as $$
declare
  v_saved text := coalesce(pg_catalog.current_setting('dispatch.mirroring', true), '');
begin
  perform pg_catalog.set_config('dispatch.mirroring', 'on', true);
  return v_saved;
end;
$$;

create function mirror_leave(p_saved text) returns void language plpgsql as $$
begin
  perform pg_catalog.set_config('dispatch.mirroring', p_saved, true);
end;
$$;

create function mirror_thread_head(p_message uuid) returns uuid language plpgsql stable as $$
declare
  v_root uuid := p_message;
  v_parent uuid;
  v_depth integer := 0;
begin
  select in_reply_to into v_parent from public.messages where id = v_root;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from public.messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  return v_root;
end;
$$;

create function mirror_message_owner(p_head uuid) returns text language sql stable as $$
  select case
    when h.issue_key is not null then null
    when h.target like 'session:%' then substring(h.target from 9)
    when h.target like 'role:%' then (select d.session_id from public.message_deliveries d
          where d.message_id = h.id and d.session_id <> '' order by d.attempt limit 1)
  end
  from public.messages h where h.id = p_head
$$;

create function mirror_message_carried_role(p_head uuid) returns text language sql stable as $$
  select case when h.issue_key is null and h.target not like 'session:%' then h.target end
  from public.messages h where h.id = p_head
$$;

create function mirror_comment_target(p_comment uuid) returns text language sql stable as $$
  select case
    when c.issue_key is null then coalesce('session:' || c.direct_session_id, c.carried_role)
    else (select case when pg_catalog.count(*) = 1 then pg_catalog.min(n.target) end from public.comment_mentions n
          where n.comment_id = c.id and (n.target like 'session:%' or n.target like 'role:%'))
  end
  from public.comments c where c.id = p_comment
$$;

create function mirror_carried_inserted(p_comment uuid) returns boolean language sql stable as $$
  select coalesce(nullif(pg_catalog.current_setting('dispatch.carried_inserted', true), ''), '[]')::jsonb ? p_comment::text
$$;

create function mirror_move_owner(p_head uuid, p_owner text) returns void language plpgsql as $$
begin
  with moved as (
    update public.comments set direct_session_id = p_owner
    where (id = p_head or reply_to = p_head)
      and direct_session_id is null and carried_role is not null and issue_key is null
    returning id
  )
  insert into public.comment_owner_moves (comment_id, moved_at)
  select id, pg_catalog.now() from moved
  on conflict (comment_id) do update set moved_at = excluded.moved_at;
end;
$$;

create function mirror_carried_revision(p_comment uuid, p_bump boolean) returns integer language plpgsql as $$
declare
  v_map jsonb := coalesce(nullif(pg_catalog.current_setting('dispatch.carried_revisions', true), ''), '{}')::jsonb;
  v_revision integer := (v_map->>p_comment::text)::integer;
  v_body text;
begin
  if v_revision is not null or not p_bump then
    return v_revision;
  end if;
  select coalesce((select revision from public.comment_block_state where comment_id = p_comment), 0) + 1 into v_revision;
  perform pg_catalog.set_config('dispatch.carried_revisions', (v_map || pg_catalog.jsonb_build_object(p_comment::text, v_revision))::text, true);
  select body into v_body from public.comments where id = p_comment and deleted_at is null;
  if found then
    insert into public.comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
    values (p_comment, v_revision, pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(v_body, 'UTF8')), 'hex'), '[]')
    on conflict (comment_id, revision) do nothing;
  end if;
  return v_revision;
end;
$$;

create function mirror_note_block_text(p_comment uuid, p_revision integer, p_block text, p_text_sha256 text) returns void language plpgsql as $$
begin
  update public.comment_block_texts_owed o
  set blocks = (select coalesce(pg_catalog.jsonb_agg(e order by ord), '[]') from pg_catalog.jsonb_array_elements(o.blocks) with ordinality as x(e, ord)
                where e->>'block_id' <> p_block)
               || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_object('block_id', p_block, 'text_sha256', p_text_sha256))
  where o.comment_id = p_comment and o.revision = p_revision
    and not o.blocks @> pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_object('block_id', p_block, 'text_sha256', p_text_sha256));
end;
$$;

create function mirror_note_revision_body(p_comment uuid, p_revision integer, p_body_sha256 text) returns void language plpgsql as $$
begin
  update public.comment_block_texts_owed set body_sha256 = p_body_sha256
  where comment_id = p_comment and revision = p_revision and body_sha256 is distinct from p_body_sha256;
end;
$$;

create function mirror_carry_message(p_message uuid) returns void language plpgsql as $$
declare
  v_created timestamptz;
  r record;
begin
  if p_message is null or not public.mirror_armed() or exists (select from public.comments where id = p_message) then
    return;
  end if;
  select created_at into v_created from public.messages where id = p_message;
  if not found then
    return;
  end if;
  perform public.mirror_message_to_comment(p_message);
  for r in select attempt from public.message_deliveries where message_id = p_message order by attempt loop
    perform public.mirror_message_delivery_to_comment(p_message, r.attempt);
  end loop;
  perform public.mirror_message_block_state_to_comment(p_message);
  for r in select block_id from public.message_blocks where message_id = p_message order by block_id loop
    perform public.mirror_message_block_to_comment(p_message, r.block_id);
  end loop;
  for r in select block_id, to_kind, to_id, kind from public.message_block_refs where message_id = p_message loop
    perform public.mirror_message_block_ref_to_comment(p_message, r.block_id, r.to_kind, r.to_id, r.kind);
  end loop;
  for r in select edited_at, edited_by from public.post_body_history where message_id = p_message loop
    perform public.mirror_message_history_to_comment(p_message, r.edited_at, r.edited_by);
  end loop;
  for r in select login from public.user_agent_thread_dismissed where message_id = p_message loop
    perform public.mirror_message_dismissal_to_comment(p_message, r.login);
  end loop;
  perform public.mirror_message_send_key_to_comment(p_message);
  for r in select to_kind, to_id from public.refs where from_kind = 'message' and from_id = p_message::text loop
    perform public.mirror_message_ref_to_comment(p_message, r.to_kind, r.to_id);
  end loop;
  perform public.mirror_owed('block_grammar_owed', 'message', p_message);
  perform public.mirror_owed('refs_decisions_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_decisions_forms_seed_owed', 'message', p_message);
  perform public.mirror_owed('refs_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_grammar_owed', 'message', p_message);
  perform public.mirror_owed('refs_result_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_store_forms_owed', 'message', p_message);
  if v_created = pg_catalog.now() then
    return;
  end if;
  for r in select request_id from public.going_request_posts where message_id = p_message loop
    perform public.mirror_going_post(r.request_id, p_message, 'message');
  end loop;
  for r in select ask_id from public.ask_rewrites where question_message = p_message loop
    perform public.mirror_ask_rewrite(r.ask_id, 'message');
  end loop;
  for r in select event_id, role from public.outbox_role_undelivered_notes where message_id = p_message loop
    perform public.mirror_role_note(r.event_id, r.role, 'message');
  end loop;
  for r in select envelope_id, role from public.kept_delivery_expiries where post_kind = 'message' and post_id = p_message loop
    perform public.mirror_kept_expiry(r.envelope_id, r.role, 'message', p_message);
  end loop;
  for r in select login, idempotency_key from public.request_keys where recovery->>'message_id' = p_message::text loop
    perform public.mirror_request_key(r.login, r.idempotency_key);
  end loop;
  for r in select login, issue_key from public.user_issue_state where dismissed ? ('pinned_items:message:' || p_message) loop
    perform public.mirror_issue_pins(r.login, r.issue_key, '[]'::jsonb, pg_catalog.jsonb_build_array('pinned_items:message:' || p_message));
  end loop;
  for r in select text_key, answers from public.word_questions where answers = 'message:' || p_message loop
    perform public.mirror_word_question(r.text_key, r.answers);
  end loop;
end;
$$;

create function mirror_carry_comment(p_comment uuid) returns void language plpgsql as $$
declare
  r record;
begin
  if p_comment is null or exists (select from public.messages where id = p_comment)
     or not exists (select from public.comments where id = p_comment and moved) then
    return;
  end if;
  perform public.mirror_comment_to_message(p_comment);
  for r in select target, attempt from public.comment_deliveries where comment_id = p_comment order by attempt loop
    perform public.mirror_comment_delivery_to_message(p_comment, r.target, r.attempt);
  end loop;
  for r in select block_id from public.comment_blocks where comment_id = p_comment loop
    perform public.mirror_comment_block_to_message(p_comment, r.block_id);
  end loop;
  perform public.mirror_comment_block_state_to_message(p_comment);
  for r in select block_id, to_kind, to_id, kind from public.comment_block_refs where comment_id = p_comment loop
    perform public.mirror_comment_block_ref_to_message(p_comment, r.block_id, r.to_kind, r.to_id, r.kind);
  end loop;
  for r in select edited_at, edited_by from public.post_body_history where comment_id = p_comment loop
    perform public.mirror_comment_history_to_message(p_comment, r.edited_at, r.edited_by);
  end loop;
  for r in select login from public.user_agent_comment_thread_dismissed where comment_id = p_comment loop
    perform public.mirror_comment_dismissal_to_message(p_comment, r.login);
  end loop;
  perform public.mirror_comment_send_key_to_message(p_comment);
  for r in select to_kind, to_id from public.refs where from_kind = 'comment' and from_id = p_comment::text loop
    perform public.mirror_comment_ref_to_message(p_comment, r.to_kind, r.to_id);
  end loop;
  perform public.mirror_owed('block_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_seed_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_result_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_store_forms_owed', 'comment', p_comment);
end;
$$;

create function mirror_message_to_comment(p_message uuid) returns void language plpgsql as $$
declare
  m public.messages%rowtype;
  c public.comments%rowtype;
  v_head uuid;
  v_owner text;
  v_role text;
  v_answers uuid;
  v_session text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  select * into m from public.messages where id = p_message;
  if not found then
    delete from public.comment_mentions where comment_id = p_message;
    delete from public.comments where id = p_message and moved;
    return;
  end if;
  perform public.mirror_carry_message(m.in_reply_to);
  v_head := public.mirror_thread_head(p_message);
  v_owner := public.mirror_message_owner(v_head);
  v_role := public.mirror_message_carried_role(v_head);
  -- A reply names its parent's block by node id, and the parent's comment holds that block as
  -- comment/<id>#<block> (mirror_message_block_to_comment).
  m.replies_to_block := pg_catalog.regexp_replace(m.replies_to_block, '^message/', 'comment/');
  select * into c from public.comments where id = p_message;
  if not found then
    insert into public.comments (id, issue_key, author, body, created_at, answers, reply_to, direct_session_id, carried_role,
                                 broadcast_id, broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by,
                                 replies_to_quote, replies_to_occurrence, moved)
    values (m.id, m.issue_key, m.author, m.body, m.created_at, m.in_reply_to, nullif(v_head, m.id), v_owner, v_role,
            m.broadcast_id, m.broadcast_position, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by,
            m.replies_to_quote, m.replies_to_occurrence, true)
    on conflict (id) do nothing;
  else
    if c.direct_session_id is null and v_owner is not null and v_role is not null then
      perform public.mirror_move_owner(v_head, v_owner);
      c.direct_session_id := v_owner;
    end if;
    v_answers := case when c.answers is null and m.in_reply_to is not distinct from c.reply_to then null else m.in_reply_to end;
    -- A post on an issue has no owner session (comments_one_owner_or_session), so a message moved
    -- back onto an issue takes its comment off the session it kept while it had none.
    v_session := case when m.issue_key is null then coalesce(c.direct_session_id, v_owner) end;
    update public.comments set
      issue_key = m.issue_key, author = m.author, body = m.body, created_at = m.created_at, answers = v_answers,
      reply_to = nullif(v_head, m.id), direct_session_id = v_session, carried_role = v_role,
      broadcast_id = m.broadcast_id, broadcast_position = m.broadcast_position, replies_to_block = m.replies_to_block,
      edited_at = m.edited_at, deleted_at = m.deleted_at, deleted_by = m.deleted_by,
      replies_to_quote = m.replies_to_quote, replies_to_occurrence = m.replies_to_occurrence
    where id = p_message
      and (issue_key, author, body, created_at, answers, reply_to, direct_session_id, carried_role, broadcast_id,
           broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by, replies_to_quote, replies_to_occurrence)
      is distinct from
          (m.issue_key, m.author, m.body, m.created_at, v_answers, nullif(v_head, m.id), v_session,
           v_role, m.broadcast_id, m.broadcast_position, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by,
           m.replies_to_quote, m.replies_to_occurrence);
    -- search_items_comment_owner (20261223091020) drops the drain's write of a comment with no
    -- issue and no document, but leaves the row it already holds, so a message moved off its issue
    -- takes its comment's row out here.
    if c.issue_key is not null and m.issue_key is null then
      delete from public.search_items where kind = 'comment' and id = p_message::text;
    end if;
  end if;
  if m.deleted_at is not null then
    update public.comment_block_texts set text = null where comment_id = p_message and text is not null;
    delete from public.comment_block_texts_owed where comment_id = p_message;
  end if;
  perform public.mirror_message_mention(p_message);
end;
$$;

create function mirror_comment_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  c public.comments%rowtype;
  v_parent uuid;
begin
  select * into c from public.comments where id = p_comment;
  if not found then
    delete from public.messages where id = p_comment;
    return;
  end if;
  if not c.moved then
    return;
  end if;
  v_parent := coalesce(c.answers, c.reply_to);
  c.replies_to_block := pg_catalog.regexp_replace(c.replies_to_block, '^comment/', 'message/');
  perform public.mirror_carry_comment(v_parent);
  update public.messages set
    issue_key = c.issue_key, author = c.author, body = c.body, created_at = c.created_at, in_reply_to = v_parent,
    broadcast_id = c.broadcast_id, broadcast_position = c.broadcast_position, replies_to_block = c.replies_to_block,
    edited_at = c.edited_at, deleted_at = c.deleted_at, deleted_by = c.deleted_by,
    replies_to_quote = c.replies_to_quote, replies_to_occurrence = c.replies_to_occurrence
  where id = p_comment
    and (issue_key, author, body, created_at, in_reply_to, broadcast_id, broadcast_position, replies_to_block,
         edited_at, deleted_at, deleted_by, replies_to_quote, replies_to_occurrence)
    is distinct from
        (c.issue_key, c.author, c.body, c.created_at, v_parent, c.broadcast_id, c.broadcast_position, c.replies_to_block,
         c.edited_at, c.deleted_at, c.deleted_by, c.replies_to_quote, c.replies_to_occurrence);
  if not found and not exists (select from public.messages where id = p_comment) then
    insert into public.messages (id, issue_key, author, body, created_at, in_reply_to, target, broadcast_id, broadcast_position,
                                 replies_to_block, edited_at, deleted_at, deleted_by, replies_to_quote, replies_to_occurrence)
    values (c.id, c.issue_key, c.author, c.body, c.created_at, v_parent, public.mirror_comment_target(c.id), c.broadcast_id,
            c.broadcast_position, c.replies_to_block, c.edited_at, c.deleted_at, c.deleted_by, c.replies_to_quote,
            c.replies_to_occurrence);
    perform pg_catalog.set_config('dispatch.carried_inserted',
      (coalesce(nullif(pg_catalog.current_setting('dispatch.carried_inserted', true), ''), '[]')::jsonb || pg_catalog.to_jsonb(p_comment::text))::text, true);
  end if;
end;
$$;

create function mirror_message_mention(p_message uuid) returns void language plpgsql as $$
declare
  v_target text;
  v_delivery text;
begin
  select m.target, (select d.delivery from public.message_deliveries d where d.message_id = m.id order by d.attempt limit 1)
  into v_target, v_delivery
  from public.messages m where m.id = p_message;
  if v_target is null or v_delivery is null then
    return;
  end if;
  insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id)
  values (p_message, v_target, v_delivery, case when v_target like 'session:%' then substring(v_target from 9) end)
  on conflict (comment_id, target) do update
    set delivery = excluded.delivery,
        resolved_session_id = coalesce(excluded.resolved_session_id, comment_mentions.resolved_session_id)
    where (comment_mentions.delivery, comment_mentions.resolved_session_id)
          is distinct from (excluded.delivery, coalesce(excluded.resolved_session_id, comment_mentions.resolved_session_id));
end;
$$;

create function mirror_comment_mentions_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  c public.comments%rowtype;
  v_target text;
  r record;
begin
  select * into c from public.comments where id = p_comment;
  if not found or not c.moved or c.issue_key is null then
    return;
  end if;
  if not public.mirror_carried_inserted(p_comment)
     and not exists (select from public.events e where (e.payload->>'id') = p_comment::text and e.type = 'comment.created') then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  v_target := public.mirror_comment_target(p_comment);
  update public.messages set target = v_target where id = p_comment and target is distinct from v_target;
  if not found then
    return;
  end if;
  delete from public.message_deliveries where message_id = p_comment;
  for r in select attempt from public.comment_deliveries where comment_id = p_comment and target = v_target order by attempt loop
    perform public.mirror_comment_delivery_to_message(p_comment, v_target, r.attempt);
  end loop;
end;
$$;

create function mirror_message_delivery_to_comment(p_message uuid, p_attempt integer) returns void language plpgsql as $$
declare
  d public.message_deliveries%rowtype;
  m public.messages%rowtype;
  v_head uuid;
  v_owner text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into m from public.messages where id = p_message;
  select * into d from public.message_deliveries where message_id = p_message and attempt = p_attempt;
  if not found then
    delete from public.comment_deliveries where comment_id = p_message and target = m.target and attempt = p_attempt;
    return;
  end if;
  if m.target is null then
    return;
  end if;
  perform public.mirror_carry_message(d.reply_id);
  update public.comment_deliveries set
    delivery = d.delivery, session_id = nullif(d.session_id, ''), envelope_id = d.envelope_id, state = d.state,
    error = d.error, reply_id = d.reply_id, created_at = d.created_at, claimed_at = d.claimed_at, duplicate = d.duplicate,
    requested_by = d.requested_by, accepted_at = d.accepted_at, accepted_as = d.accepted_as, urgency = d.urgency,
    connected_only = d.connected_only, withdrawn_at = d.withdrawn_at, command_outcome = d.command_outcome,
    command_outcome_at = d.command_outcome_at
  where comment_id = p_message and target = m.target and attempt = p_attempt
    and (delivery, session_id, envelope_id, state, error, reply_id, created_at, claimed_at, duplicate, requested_by,
         accepted_at, accepted_as, urgency, connected_only, withdrawn_at, command_outcome, command_outcome_at)
    is distinct from
        (d.delivery, nullif(d.session_id, ''), d.envelope_id, d.state, d.error, d.reply_id, d.created_at, d.claimed_at,
         d.duplicate, d.requested_by, d.accepted_at, d.accepted_as, d.urgency, d.connected_only, d.withdrawn_at,
         d.command_outcome, d.command_outcome_at);
  if not found then
    insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error, reply_id,
                                           created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency,
                                           connected_only, withdrawn_at, command_outcome, command_outcome_at,
                                           queues_unknown_session)
    values (p_message, m.target, p_attempt, d.delivery, nullif(d.session_id, ''), d.envelope_id, d.state, d.error, d.reply_id,
            d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at, d.accepted_as, d.urgency,
            d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at, true)
    on conflict (comment_id, target, attempt) do nothing;
  end if;
  if d.accepted_at is not null then
    insert into public.comment_acceptances (comment_id) values (p_message) on conflict (comment_id) do nothing;
  end if;
  perform public.mirror_message_mention(p_message);
  if m.issue_key is null and m.target like 'role:%' and d.session_id <> '' then
    v_head := public.mirror_thread_head(p_message);
    v_owner := public.mirror_message_owner(v_head);
    if v_owner is not null then
      perform public.mirror_move_owner(v_head, v_owner);
    end if;
  end if;
end;
$$;

create function mirror_comment_delivery_to_message(p_comment uuid, p_target text, p_attempt integer) returns void language plpgsql as $$
declare
  d public.comment_deliveries%rowtype;
  v_moved boolean;
  v_reply uuid;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  if not exists (select from public.messages where id = p_comment and target = p_target) then
    return;
  end if;
  select * into d from public.comment_deliveries where comment_id = p_comment and target = p_target and attempt = p_attempt;
  if not found then
    delete from public.message_deliveries where message_id = p_comment and attempt = p_attempt;
    return;
  end if;
  perform public.mirror_carry_comment(d.reply_id);
  if exists (select from public.messages where id = d.reply_id) then
    v_reply := d.reply_id;
  end if;
  update public.message_deliveries set
    delivery = d.delivery, session_id = coalesce(d.session_id, ''), envelope_id = d.envelope_id, state = d.state,
    error = d.error, reply_id = v_reply, created_at = d.created_at, claimed_at = d.claimed_at, duplicate = d.duplicate,
    requested_by = d.requested_by, accepted_at = d.accepted_at, accepted_as = d.accepted_as, urgency = d.urgency,
    connected_only = d.connected_only, withdrawn_at = d.withdrawn_at, command_outcome = d.command_outcome,
    command_outcome_at = d.command_outcome_at
  where message_id = p_comment and attempt = p_attempt
    and (delivery, session_id, envelope_id, state, error, reply_id, created_at, claimed_at, duplicate, requested_by,
         accepted_at, accepted_as, urgency, connected_only, withdrawn_at, command_outcome, command_outcome_at)
    is distinct from
        (d.delivery, coalesce(d.session_id, ''), d.envelope_id, d.state, d.error, v_reply, d.created_at, d.claimed_at,
         d.duplicate, d.requested_by, d.accepted_at, d.accepted_as, d.urgency, d.connected_only, d.withdrawn_at,
         d.command_outcome, d.command_outcome_at);
  if not found then
    insert into public.message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, error, reply_id,
                                           created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency,
                                           connected_only, withdrawn_at, command_outcome, command_outcome_at)
    values (p_comment, p_attempt, d.delivery, coalesce(d.session_id, ''), d.envelope_id, d.state, d.error, v_reply,
            d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at, d.accepted_as, d.urgency,
            d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at)
    on conflict (message_id, attempt) do nothing;
  end if;
end;
$$;

create function mirror_message_block_to_comment(p_message uuid, p_block text) returns void language plpgsql as $$
declare
  b public.message_blocks%rowtype;
  cb public.comment_blocks%rowtype;
  v_text boolean;
  v_revision integer;
  v_number integer;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into b from public.message_blocks where message_id = p_message and block_id = p_block;
  if not found then
    delete from public.comment_blocks where comment_id = p_message and block_id = p_block;
    return;
  end if;
  select * into cb from public.comment_blocks where comment_id = p_message and block_id = p_block;
  if found and (cb.node_id, cb.position, cb.type, cb.text_sha256, cb.excerpt, cb.created_at, cb.made_at, cb.changed_at, cb.removed_at)
     is not distinct from
     (pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type, b.text_sha256, b.excerpt, b.created_at, b.made_at,
      b.changed_at, b.removed_at) then
    return;
  end if;
  v_text := cb.comment_id is null or cb.text_sha256 is distinct from b.text_sha256
            or (cb.removed_at is null) is distinct from (b.removed_at is null);
  v_revision := public.mirror_carried_revision(p_message, v_text or cb.position is distinct from b.position or cb.type is distinct from b.type);
  if cb.comment_id is null then
    insert into public.comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
                                       changed_revision, changed_at, removed_at)
    values (p_message, p_block, pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type, b.text_sha256,
            b.excerpt, b.created_at, b.made_at, v_revision, b.changed_at, b.removed_at)
    on conflict (comment_id, block_id) do nothing;
  else
    update public.comment_blocks set
      node_id = pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), position = b.position, type = b.type,
      text_sha256 = b.text_sha256, excerpt = b.excerpt, created_at = b.created_at, made_at = b.made_at,
      changed_at = b.changed_at, removed_at = b.removed_at,
      changed_revision = case when v_text and b.removed_at is null then v_revision else changed_revision end
    where comment_id = p_message and block_id = p_block;
  end if;
  if v_text then
    perform public.mirror_note_block_text(p_message, v_revision, p_block, case when b.removed_at is null then b.text_sha256 end);
  end if;
  v_number := coalesce(substring(p_block from '^b([0-9]+)$')::integer, 0);
  update public.comment_block_state set revision = greatest(revision, coalesce(v_revision, 0)), next_block = greatest(next_block, v_number + 1)
  where comment_id = p_message and (revision < coalesce(v_revision, 0) or next_block < v_number + 1);
  if not found and not exists (select from public.comment_block_state where comment_id = p_message) then
    insert into public.comment_block_state (comment_id, revision, next_block) values (p_message, coalesce(v_revision, 0), v_number + 1)
    on conflict (comment_id) do nothing;
  end if;
end;
$$;

create function mirror_comment_block_to_message(p_comment uuid, p_block text) returns void language plpgsql as $$
declare
  b public.comment_blocks%rowtype;
  v_moved boolean;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into b from public.comment_blocks where comment_id = p_comment and block_id = p_block;
  if not found then
    delete from public.message_blocks where message_id = p_comment and block_id = p_block;
    return;
  end if;
  update public.message_blocks set
    node_id = pg_catalog.regexp_replace(b.node_id, '^comment/', 'message/'), position = b.position, type = b.type,
    text_sha256 = b.text_sha256, excerpt = b.excerpt, created_at = b.created_at, made_at = coalesce(b.made_at, b.changed_at),
    changed_at = b.changed_at, removed_at = b.removed_at
  where message_id = p_comment and block_id = p_block
    and (node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_at, removed_at)
    is distinct from
        (pg_catalog.regexp_replace(b.node_id, '^comment/', 'message/'), b.position, b.type, b.text_sha256, b.excerpt, b.created_at,
         coalesce(b.made_at, b.changed_at), b.changed_at, b.removed_at);
  if not found then
    insert into public.message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
                                       changed_at, removed_at)
    values (p_comment, p_block, pg_catalog.regexp_replace(b.node_id, '^comment/', 'message/'), b.position, b.type, b.text_sha256,
            b.excerpt, b.created_at, coalesce(b.made_at, b.changed_at), b.changed_at, b.removed_at)
    on conflict (message_id, block_id) do nothing;
  end if;
end;
$$;

create function mirror_message_block_state_to_comment(p_message uuid) returns void language plpgsql as $$
declare
  s public.message_block_state%rowtype;
  cs public.comment_block_state%rowtype;
  v_revision integer;
  v_next integer;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into s from public.message_block_state where message_id = p_message;
  if not found then
    delete from public.comment_block_state where comment_id = p_message;
    return;
  end if;
  select * into cs from public.comment_block_state where comment_id = p_message;
  v_revision := public.mirror_carried_revision(p_message,
    s.body_sha256 is not null and (cs.comment_id is null or cs.body_sha256 is distinct from s.body_sha256 or cs.revision = 0));
  select greatest(coalesce(cs.next_block, 1), coalesce(pg_catalog.max(substring(block_id from '^b([0-9]+)$')::integer), 0) + 1)
  into v_next from public.comment_blocks where comment_id = p_message;
  update public.comment_block_state set
    revision = coalesce(v_revision, revision), body_sha256 = s.body_sha256, owed_at = s.owed_at,
    windows_owed_at = s.windows_owed_at, next_block = greatest(next_block, v_next)
  where comment_id = p_message
    and (revision, body_sha256, owed_at, windows_owed_at, next_block)
    is distinct from (coalesce(v_revision, revision), s.body_sha256, s.owed_at, s.windows_owed_at, greatest(next_block, v_next));
  if not found and not exists (select from public.comment_block_state where comment_id = p_message) then
    insert into public.comment_block_state (comment_id, revision, body_sha256, owed_at, windows_owed_at, next_block)
    values (p_message, coalesce(v_revision, 0), s.body_sha256, s.owed_at, s.windows_owed_at, v_next)
    on conflict (comment_id) do nothing;
  end if;
  if v_revision is not null and s.body_sha256 is not null then
    perform public.mirror_note_revision_body(p_message, v_revision, s.body_sha256);
  end if;
end;
$$;

create function mirror_comment_block_state_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  s public.comment_block_state%rowtype;
  v_moved boolean;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into s from public.comment_block_state where comment_id = p_comment;
  if not found then
    delete from public.message_block_state where message_id = p_comment;
    return;
  end if;
  update public.message_block_state set body_sha256 = s.body_sha256, owed_at = s.owed_at, windows_owed_at = s.windows_owed_at
  where message_id = p_comment
    and (body_sha256, owed_at, windows_owed_at) is distinct from (s.body_sha256, s.owed_at, s.windows_owed_at);
  if not found then
    insert into public.message_block_state (message_id, body_sha256, owed_at, windows_owed_at)
    values (p_comment, s.body_sha256, s.owed_at, s.windows_owed_at)
    on conflict (message_id) do nothing;
  end if;
end;
$$;

create function mirror_message_block_ref_to_comment(p_message uuid, p_block text, p_to_kind text, p_to_id text, p_kind text)
returns void language plpgsql as $$
declare
  r public.message_block_refs%rowtype;
begin
  -- The base's index of a message with no issue records no reference (refs/item_blocks.go), and
  -- would delete one it found, so a post with no issue has its references on the comment side
  -- alone, as its reference queues are.
  if not public.mirror_armed() or not exists (select from public.messages where id = p_message and issue_key is not null) then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into r from public.message_block_refs
  where message_id = p_message and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
  if not found then
    delete from public.comment_block_refs
    where comment_id = p_message and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
    return;
  end if;
  update public.comment_block_refs set
    from_node = pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), created_at = r.created_at, source_seq = r.source_seq
  where comment_id = p_message and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind
    and (from_node, created_at, source_seq)
    is distinct from (pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), r.created_at, r.source_seq);
  if not found then
    insert into public.comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
    values (p_message, p_block, pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), p_to_kind, p_to_id, p_kind,
            r.created_at, r.source_seq)
    on conflict (comment_id, block_id, to_kind, to_id, kind) do nothing;
  end if;
end;
$$;

create function mirror_comment_block_ref_to_message(p_comment uuid, p_block text, p_to_kind text, p_to_id text, p_kind text)
returns void language plpgsql as $$
declare
  r public.comment_block_refs%rowtype;
  v_moved boolean;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false or exists (select from public.comments where id = p_comment and issue_key is null) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into r from public.comment_block_refs
  where comment_id = p_comment and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
  if not found then
    delete from public.message_block_refs
    where message_id = p_comment and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
    return;
  end if;
  update public.message_block_refs set
    from_node = pg_catalog.regexp_replace(r.from_node, '^comment/', 'message/'), created_at = r.created_at, source_seq = r.source_seq
  where message_id = p_comment and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind
    and (from_node, created_at, source_seq)
    is distinct from (pg_catalog.regexp_replace(r.from_node, '^comment/', 'message/'), r.created_at, r.source_seq);
  if not found then
    insert into public.message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
    values (p_comment, p_block, pg_catalog.regexp_replace(r.from_node, '^comment/', 'message/'), p_to_kind, p_to_id, p_kind,
            r.created_at, r.source_seq)
    on conflict (message_id, block_id, to_kind, to_id, kind) do nothing;
  end if;
end;
$$;

create function mirror_message_history_to_comment(p_message uuid, p_edited_at timestamptz, p_edited_by jsonb)
returns void language plpgsql as $$
declare
  v_body text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select body into v_body from public.post_body_history
  where message_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by order by id limit 1;
  if not found then
    delete from public.post_body_history where comment_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by;
    return;
  end if;
  update public.post_body_history set body = v_body
  where comment_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by and body is distinct from v_body;
  if not found and not exists (select from public.post_body_history
                               where comment_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by) then
    insert into public.post_body_history (comment_id, body, edited_by, edited_at) values (p_message, v_body, p_edited_by, p_edited_at);
  end if;
end;
$$;

create function mirror_comment_history_to_message(p_comment uuid, p_edited_at timestamptz, p_edited_by jsonb)
returns void language plpgsql as $$
declare
  v_body text;
  v_moved boolean;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select body into v_body from public.post_body_history
  where comment_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by order by id limit 1;
  if not found then
    delete from public.post_body_history where message_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by;
    return;
  end if;
  update public.post_body_history set body = v_body
  where message_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by and body is distinct from v_body;
  if not found and not exists (select from public.post_body_history
                               where message_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by) then
    insert into public.post_body_history (message_id, body, edited_by, edited_at) values (p_comment, v_body, p_edited_by, p_edited_at);
  end if;
end;
$$;

create function mirror_going_post(p_request uuid, p_post uuid, p_from text) returns void language plpgsql as $$
begin
  if p_from = 'message' and not public.mirror_armed() then
    return;
  end if;
  if p_from = 'message' then
    perform public.mirror_carry_message(p_post);
    if exists (select from public.going_request_posts where request_id = p_request and message_id = p_post) then
      insert into public.going_request_posts (request_id, comment_id)
      select p_request, p_post
      where not exists (select from public.going_request_posts where request_id = p_request and comment_id = p_post);
    else
      delete from public.going_request_posts where request_id = p_request and comment_id = p_post;
    end if;
  elsif not exists (select from public.comments where id = p_post and not moved) then
    perform public.mirror_carry_comment(p_post);
    if exists (select from public.going_request_posts where request_id = p_request and comment_id = p_post) then
      insert into public.going_request_posts (request_id, message_id)
      select p_request, p_post
      where exists (select from public.messages where id = p_post)
        and not exists (select from public.going_request_posts where request_id = p_request and message_id = p_post);
    else
      delete from public.going_request_posts where request_id = p_request and message_id = p_post;
    end if;
  end if;
end;
$$;

create function mirror_message_dismissal_to_comment(p_message uuid, p_login text) returns void language plpgsql as $$
declare
  v_at timestamptz;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select dismissed_at into v_at from public.user_agent_thread_dismissed where message_id = p_message and login = p_login;
  if not found then
    delete from public.user_agent_comment_thread_dismissed where comment_id = p_message and login = p_login;
    return;
  end if;
  insert into public.user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values (p_message, p_login, v_at)
  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
    where user_agent_comment_thread_dismissed.dismissed_at is distinct from excluded.dismissed_at;
end;
$$;

create function mirror_comment_dismissal_to_message(p_comment uuid, p_login text) returns void language plpgsql as $$
declare
  v_at timestamptz;
begin
  if exists (select from public.comments where id = p_comment and not moved) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select dismissed_at into v_at from public.user_agent_comment_thread_dismissed where comment_id = p_comment and login = p_login;
  if not found then
    delete from public.user_agent_thread_dismissed where message_id = p_comment and login = p_login;
    return;
  end if;
  if exists (select from public.messages where id = p_comment) then
    insert into public.user_agent_thread_dismissed (message_id, login, dismissed_at) values (p_comment, p_login, v_at)
    on conflict (message_id, login) do update set dismissed_at = excluded.dismissed_at
      where user_agent_thread_dismissed.dismissed_at is distinct from excluded.dismissed_at;
  end if;
end;
$$;

create function mirror_message_send_key_to_comment(p_message uuid) returns void language plpgsql as $$
declare
  v_key text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select send_request_key into v_key from public.message_send_request_keys where message_id = p_message;
  if not found then
    delete from public.comment_send_request_keys where comment_id = p_message;
    return;
  end if;
  -- message_send_request_keys holds no foreign key to messages, so a key can name a message that
  -- is not stored, whose comment the twin's foreign key would refuse.
  if not exists (select from public.comments where id = p_message) then
    return;
  end if;
  insert into public.comment_send_request_keys (comment_id, send_request_key) values (p_message, v_key)
  on conflict (comment_id) do update set send_request_key = excluded.send_request_key
    where comment_send_request_keys.send_request_key is distinct from excluded.send_request_key;
end;
$$;

create function mirror_comment_send_key_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  v_key text;
begin
  if exists (select from public.comments where id = p_comment and not moved) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select send_request_key into v_key from public.comment_send_request_keys where comment_id = p_comment;
  if not found then
    delete from public.message_send_request_keys where message_id = p_comment;
    return;
  end if;
  if exists (select from public.messages where id = p_comment) then
    insert into public.message_send_request_keys (message_id, send_request_key) values (p_comment, v_key)
    on conflict (message_id) do update set send_request_key = excluded.send_request_key
      where message_send_request_keys.send_request_key is distinct from excluded.send_request_key;
  end if;
end;
$$;

create function mirror_ask_rewrite(p_ask uuid, p_from text) returns void language plpgsql as $$
declare
  a public.ask_rewrites%rowtype;
begin
  if p_from = 'message' and not public.mirror_armed() then
    return;
  end if;
  select * into a from public.ask_rewrites where ask_id = p_ask;
  if not found then
    return;
  end if;
  if p_from = 'message' then
    perform public.mirror_carry_message(a.question_message);
    update public.ask_rewrites set question_comment = question_message
    where ask_id = p_ask and question_comment is distinct from question_message;
  elsif a.question_comment is not null and exists (select from public.comments where id = a.question_comment and moved) then
    perform public.mirror_carry_comment(a.question_comment);
    update public.ask_rewrites set question_message = question_comment
    where ask_id = p_ask and question_message is distinct from question_comment;
  end if;
end;
$$;

create function mirror_role_note(p_event bigint, p_role text, p_from text) returns void language plpgsql as $$
declare
  n public.outbox_role_undelivered_notes%rowtype;
begin
  if p_from = 'message' and not public.mirror_armed() then
    return;
  end if;
  select * into n from public.outbox_role_undelivered_notes where event_id = p_event and role = p_role;
  if not found then
    return;
  end if;
  if p_from = 'message' then
    perform public.mirror_carry_message(n.message_id);
    update public.outbox_role_undelivered_notes set comment_id = message_id
    where event_id = p_event and role = p_role and comment_id is distinct from message_id;
  elsif n.comment_id is not null and exists (select from public.comments where id = n.comment_id and moved) then
    perform public.mirror_carry_comment(n.comment_id);
    update public.outbox_role_undelivered_notes set message_id = comment_id
    where event_id = p_event and role = p_role and message_id is distinct from comment_id;
  end if;
end;
$$;

create function mirror_kept_expiry(p_envelope text, p_role text, p_kind text, p_post uuid) returns void language plpgsql as $$
declare
  k public.kept_delivery_expiries%rowtype;
  v_twin text := case p_kind when 'message' then 'comment' else 'message' end;
begin
  if p_kind = 'message' and not public.mirror_armed() then
    return;
  end if;
  if p_kind = 'message' then
    perform public.mirror_carry_message(p_post);
    if not exists (select from public.comments where id = p_post) then
      return;
    end if;
  elsif exists (select from public.comments where id = p_post and not moved) then
    return;
  else
    perform public.mirror_carry_comment(p_post);
    if not exists (select from public.messages where id = p_post) then
      return;
    end if;
  end if;
  select * into k from public.kept_delivery_expiries
  where envelope_id = p_envelope and role = p_role and post_kind = p_kind and post_id = p_post;
  if not found then
    delete from public.kept_delivery_expiries
    where envelope_id = p_envelope and role = p_role and post_kind = v_twin and post_id = p_post;
    return;
  end if;
  insert into public.kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, recorded_at)
  values (p_envelope, p_role, v_twin, p_post, k.forward_unconfirmed, k.recorded_at)
  on conflict (envelope_id, role, post_kind, post_id) do update
    set forward_unconfirmed = excluded.forward_unconfirmed, recorded_at = excluded.recorded_at
    where (kept_delivery_expiries.forward_unconfirmed, kept_delivery_expiries.recorded_at)
          is distinct from (excluded.forward_unconfirmed, excluded.recorded_at);
end;
$$;

create function mirror_request_key(p_login text, p_key text) returns void language plpgsql as $$
declare
  v_recovery jsonb;
begin
  if not public.mirror_armed() then
    return;
  end if;
  select recovery into v_recovery from public.request_keys where login = p_login and idempotency_key = p_key;
  if not coalesce(v_recovery ? 'message_id', false)
     or (v_recovery->>'comment_id') is not distinct from (v_recovery->>'message_id') then
    return;
  end if;
  if (v_recovery->>'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    perform public.mirror_carry_message((v_recovery->>'message_id')::uuid);
  end if;
  update public.request_keys set recovery = recovery || pg_catalog.jsonb_build_object('comment_id', recovery->'message_id')
  where login = p_login and idempotency_key = p_key;
end;
$$;

create function mirror_message_ref_to_comment(p_message uuid, p_to_kind text, p_to_id text) returns void language plpgsql as $$
declare
  r public.refs%rowtype;
begin
  if not public.mirror_armed() or not exists (select from public.messages where id = p_message and issue_key is not null) then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into r from public.refs where from_kind = 'message' and from_id = p_message::text and to_kind = p_to_kind and to_id = p_to_id;
  if not found then
    delete from public.refs where from_kind = 'comment' and from_id = p_message::text and to_kind = p_to_kind and to_id = p_to_id;
    return;
  end if;
  update public.refs set kind = r.kind, created_at = r.created_at, source_seq = r.source_seq, excerpt_block_id = r.excerpt_block_id,
                         excerpt_text = r.excerpt_text, excerpt_version = r.excerpt_version
  where from_kind = 'comment' and from_id = p_message::text and to_kind = p_to_kind and to_id = p_to_id
    and (kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    is distinct from (r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text, r.excerpt_version);
  if not found then
    insert into public.refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    values ('comment', p_message::text, p_to_kind, p_to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id,
            r.excerpt_text, r.excerpt_version)
    on conflict (from_kind, from_id, to_kind, to_id) do nothing;
  end if;
end;
$$;

create function mirror_comment_ref_to_message(p_comment uuid, p_to_kind text, p_to_id text) returns void language plpgsql as $$
declare
  r public.refs%rowtype;
begin
  if exists (select from public.comments where id = p_comment and (not moved or issue_key is null)) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into r from public.refs where from_kind = 'comment' and from_id = p_comment::text and to_kind = p_to_kind and to_id = p_to_id;
  if not found then
    delete from public.refs where from_kind = 'message' and from_id = p_comment::text and to_kind = p_to_kind and to_id = p_to_id;
    return;
  end if;
  if not exists (select from public.messages where id = p_comment) then
    return;
  end if;
  update public.refs set kind = r.kind, created_at = r.created_at, source_seq = r.source_seq, excerpt_block_id = r.excerpt_block_id,
                         excerpt_text = r.excerpt_text, excerpt_version = r.excerpt_version
  where from_kind = 'message' and from_id = p_comment::text and to_kind = p_to_kind and to_id = p_to_id
    and (kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    is distinct from (r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text, r.excerpt_version);
  if not found then
    insert into public.refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    values ('message', p_comment::text, p_to_kind, p_to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id,
            r.excerpt_text, r.excerpt_version)
    on conflict (from_kind, from_id, to_kind, to_id) do nothing;
  end if;
end;
$$;

create function mirror_issue_pins(p_login text, p_issue text, p_old jsonb, p_new jsonb) returns void language plpgsql as $$
declare
  v_pins jsonb;
  v_add jsonb := '[]';
  v_drop text[] := '{}';
  e text;
  v_id text;
begin
  for e in select pg_catalog.jsonb_array_elements_text(p_new) except select pg_catalog.jsonb_array_elements_text(p_old) loop
    if e like 'pinned_items:message:%' and public.mirror_armed() then
      v_id := substring(e from 22);
      if v_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
        perform public.mirror_carry_message(v_id::uuid);
      end if;
      v_add := v_add || pg_catalog.to_jsonb('pinned_items:comment:' || v_id);
    elsif e like 'pinned_items:comment:%' then
      v_id := substring(e from 22);
      if v_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
         and exists (select from public.comments where id = v_id::uuid and moved) then
        perform public.mirror_carry_comment(v_id::uuid);
        v_add := v_add || pg_catalog.to_jsonb('pinned_items:message:' || v_id);
      end if;
    end if;
  end loop;
  for e in select pg_catalog.jsonb_array_elements_text(p_old) except select pg_catalog.jsonb_array_elements_text(p_new) loop
    if e like 'pinned_items:message:%' then
      v_drop := v_drop || ('pinned_items:comment:' || substring(e from 22));
    elsif e like 'pinned_items:comment:%' then
      v_id := substring(e from 22);
      if v_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
         and exists (select from public.comments where id = v_id::uuid and moved) then
        v_drop := v_drop || ('pinned_items:message:' || v_id);
      end if;
    end if;
  end loop;
  select dismissed into v_pins from public.user_issue_state where login = p_login and issue_key = p_issue;
  if not found then
    return;
  end if;
  v_pins := (select coalesce(pg_catalog.jsonb_agg(x.e order by x.ord), '[]') from pg_catalog.jsonb_array_elements(v_pins) with ordinality as x(e, ord)
             where not (x.e #>> '{}') = any (v_drop))
            || (select coalesce(pg_catalog.jsonb_agg(a.e order by a.ord), '[]') from pg_catalog.jsonb_array_elements(v_add) with ordinality as a(e, ord)
                where not v_pins @> pg_catalog.jsonb_build_array(a.e));
  update public.user_issue_state set dismissed = v_pins
  where login = p_login and issue_key = p_issue and dismissed is distinct from v_pins;
end;
$$;

create function mirror_word_question(p_text_key text, p_answers text) returns void language plpgsql as $$
declare
  q public.word_questions%rowtype;
  v_kind text := pg_catalog.split_part(p_answers, ':', 1);
  v_post text := substring(p_answers from position(':' in p_answers) + 1);
  v_twin_answers text;
  v_twin_key text;
begin
  if v_kind not in ('message', 'comment')
     or v_post !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
     or (v_kind = 'message' and not public.mirror_armed()) then
    return;
  end if;
  if v_kind = 'message' then
    v_twin_answers := 'comment:' || v_post;
    v_twin_key := case when p_text_key like '%:message' then pg_catalog.left(p_text_key, -8) else p_text_key || ':comment' end;
  else
    if exists (select from public.comments where id = v_post::uuid and not moved) then
      return;
    end if;
    v_twin_answers := 'message:' || v_post;
    v_twin_key := case when p_text_key like '%:comment' then pg_catalog.left(p_text_key, -8) else p_text_key || ':message' end;
  end if;
  select * into q from public.word_questions where text_key = p_text_key and answers = p_answers;
  if not found then
    delete from public.word_questions where text_key = v_twin_key and answers = v_twin_answers;
    return;
  end if;
  if v_kind = 'message' then
    perform public.mirror_carry_message(v_post::uuid);
  else
    perform public.mirror_carry_comment(v_post::uuid);
  end if;
  update public.word_questions set
    source = q.source, event_id = q.event_id, person = q.person, project = q.project, written_at = q.written_at, day = q.day,
    kind = q.kind, answers = v_twin_answers, verdict = q.verdict, words = q.words, model = q.model, state = q.state,
    attempts = q.attempts, next_attempt_at = q.next_attempt_at, last_error = q.last_error, created_at = q.created_at
  where text_key = v_twin_key
    and (source, event_id, person, project, written_at, day, kind, answers, verdict, words, model, state, attempts,
         next_attempt_at, last_error, created_at)
    is distinct from
        (q.source, q.event_id, q.person, q.project, q.written_at, q.day, q.kind, v_twin_answers, q.verdict, q.words, q.model,
         q.state, q.attempts, q.next_attempt_at, q.last_error, q.created_at);
  if not found then
    insert into public.word_questions (source, text_key, event_id, person, project, written_at, day, kind, answers, verdict, words,
                                       model, state, attempts, next_attempt_at, last_error, created_at)
    values (q.source, v_twin_key, q.event_id, q.person, q.project, q.written_at, q.day, q.kind, v_twin_answers, q.verdict,
            q.words, q.model, q.state, q.attempts, q.next_attempt_at, q.last_error, q.created_at)
    on conflict (text_key) do nothing;
  end if;
end;
$$;

-- Each queue has statements of its own rather than one statement whose table a value names: the
-- migrations' event-id guard (TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault) refuses SQL it
-- cannot read.
create function mirror_owed(p_queue text, p_kind text, p_id uuid) returns void language plpgsql as $$
declare
  v_twin text := case p_kind when 'message' then 'comment' else 'message' end;
  v_enqueued timestamptz;
begin
  if p_kind = 'message' then
    if not public.mirror_armed() or not exists (select from public.messages where id = p_id and issue_key is not null) then
      return;
    end if;
    perform public.mirror_carry_message(p_id);
  else
    if exists (select from public.comments where id = p_id and (not moved or issue_key is null)) then
      return;
    end if;
    perform public.mirror_carry_comment(p_id);
  end if;
  if p_queue = 'block_grammar_owed' then
    select enqueued_at into v_enqueued from public.block_grammar_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.block_grammar_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.block_grammar_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_decisions_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_decisions_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_decisions_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_decisions_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_decisions_forms_seed_owed' then
    select enqueued_at into v_enqueued from public.refs_decisions_forms_seed_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_decisions_forms_seed_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_decisions_forms_seed_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_grammar_owed' then
    select enqueued_at into v_enqueued from public.refs_grammar_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_grammar_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_grammar_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_result_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_result_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_result_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_result_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_store_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_store_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_store_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_store_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  else
    raise exception 'mirror_owed: % is no owed-record queue of a pair', p_queue;
  end if;
end;
$$;

create function mirror_owed_queue() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    if old.kind in ('message', 'comment') then
      perform public.mirror_owed(tg_table_name, old.kind, old.id);
    end if;
  else
    if new.kind in ('message', 'comment') then
      perform public.mirror_owed(tg_table_name, new.kind, new.id);
    end if;
    if tg_op = 'UPDATE' and (old.kind, old.id) is distinct from (new.kind, new.id) and old.kind in ('message', 'comment') then
      perform public.mirror_owed(tg_table_name, old.kind, old.id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;
