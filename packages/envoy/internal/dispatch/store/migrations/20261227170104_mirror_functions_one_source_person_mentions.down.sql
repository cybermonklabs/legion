-- The rollback an operator runs by hand: the carry and the owed-record pair function take back the
-- bodies of 20261227170020, which carry neither one-source queue nor a person named on a post, and
-- the person pair function goes.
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
  perform public.mirror_owed('block_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_seed_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_result_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_store_forms_owed', 'comment', p_comment);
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

drop function mirror_person_mention(uuid, text, text);
