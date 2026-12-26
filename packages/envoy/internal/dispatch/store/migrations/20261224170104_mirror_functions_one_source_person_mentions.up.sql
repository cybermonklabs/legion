-- 20261224170104_mirror_functions_one_source_person_mentions.up.sql
--
-- The mirror functions of the three pairs the base's newest tables add to a moved post: its rows of
-- the two one-source queues, refs_one_source_owed and refs_one_source_seed_owed (20261224033128),
-- and the people named on it, item_person_mentions (20261223075556). It comes before their
-- triggers (20261224170106 to 20261224170108) and the arm (20261224170109), as
-- 20261224170020 comes before every other trigger, so no trigger calls a function that does not
-- exist yet and no function writes a twin before every trigger stands.
--
-- The two queues are owed-record queues like the others: mirror_owed takes each by its own
-- statements, the same as refs_forms_owed's, so a moved post on an issue owes its ('comment', id)
-- row exactly while it owes its ('message', id) row, and a direct post's rows have no twin.
--
-- A person named on a moved post is named on both sides: a message_id row and the comment_id row of
-- the same person, with the same writer (mirror_person_mention). The table has a partial unique
-- index on each side's key, so a twin is upserted there by that key and only where the writer
-- differs, and a missing row deletes its twin. A message the copy has not reached is carried whole
-- first, and a comment that is not a moved post has no message side.
--
-- mirror_carry_message and mirror_carry_comment, which carry a post whole, carry these three pairs
-- too: the person rows beside the post's other indexed side records, before a message the
-- transaction itself inserted returns, since item_person_mentions holds an index on each side's
-- post.
--
-- `create function` and `create or replace function` take no lock on any table. Half a second,
-- shorter than deadlock_timeout, bounds the catalog writes as every migration of this release does
-- (internal/pgmigrate/doc.go). The release before this one calls none of these functions. The
-- rollback is its .down.sql, which puts back the earlier bodies.
set local lock_timeout = '500ms';

create function mirror_person_mention(p_post uuid, p_login text, p_from text) returns void language plpgsql as $$
declare
  v_writer jsonb;
begin
  if p_from = 'message' then
    if not public.mirror_armed() then
      return;
    end if;
    perform public.mirror_carry_message(p_post);
    select writer into v_writer from public.item_person_mentions where message_id = p_post and login = p_login;
    if not found then
      delete from public.item_person_mentions where comment_id = p_post and login = p_login;
      return;
    end if;
    if not exists (select from public.comments where id = p_post) then
      return;
    end if;
    insert into public.item_person_mentions as c (comment_id, login, writer) values (p_post, p_login, v_writer)
    on conflict (comment_id, login) where comment_id is not null do update set writer = excluded.writer
      where c.writer is distinct from excluded.writer;
  elsif not exists (select from public.comments where id = p_post and not moved) then
    perform public.mirror_carry_comment(p_post);
    select writer into v_writer from public.item_person_mentions where comment_id = p_post and login = p_login;
    if not found then
      delete from public.item_person_mentions where message_id = p_post and login = p_login;
      return;
    end if;
    if exists (select from public.messages where id = p_post) then
      insert into public.item_person_mentions as m (message_id, login, writer) values (p_post, p_login, v_writer)
      on conflict (message_id, login) where message_id is not null do update set writer = excluded.writer
        where m.writer is distinct from excluded.writer;
    end if;
  end if;
end;
$$;

create or replace function mirror_owed(p_queue text, p_kind text, p_id uuid) returns void language plpgsql as $$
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
  elsif p_queue = 'refs_one_source_owed' then
    select enqueued_at into v_enqueued from public.refs_one_source_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_one_source_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_one_source_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_one_source_seed_owed' then
    select enqueued_at into v_enqueued from public.refs_one_source_seed_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_one_source_seed_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_one_source_seed_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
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

create or replace function mirror_carry_message(p_message uuid) returns void language plpgsql as $$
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
  for r in select login from public.item_person_mentions where message_id = p_message loop
    perform public.mirror_person_mention(p_message, r.login, 'message');
  end loop;
  perform public.mirror_owed('block_grammar_owed', 'message', p_message);
  perform public.mirror_owed('refs_decisions_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_decisions_forms_seed_owed', 'message', p_message);
  perform public.mirror_owed('refs_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_grammar_owed', 'message', p_message);
  perform public.mirror_owed('refs_one_source_owed', 'message', p_message);
  perform public.mirror_owed('refs_one_source_seed_owed', 'message', p_message);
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

create or replace function mirror_carry_comment(p_comment uuid) returns void language plpgsql as $$
declare
  r record;
begin
  if p_comment is null or exists (select from public.messages where id = p_comment)
     or not exists (select from public.comments where id = p_comment and moved) then
    return;
  end if;
  perform public.mirror_comment_to_message(p_comment);
  for r in select target, attempt from public.comment_deliveries where comment_id = p_comment
           order by post_attempt nulls last, target, attempt loop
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
  for r in select login from public.item_person_mentions where comment_id = p_comment loop
    perform public.mirror_person_mention(p_comment, r.login, 'comment');
  end loop;
  perform public.mirror_owed('block_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_seed_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_one_source_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_one_source_seed_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_result_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_store_forms_owed', 'comment', p_comment);
end;
$$;
