-- The rollback an operator runs by hand, once no build that writes messages serves beside this
-- release: a message and its comment are then two records that no write keeps together.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the table, so
-- the next upgrade grants that again.
drop trigger write_comment_of_message on messages;
drop trigger write_comment_history_of_message on post_body_history;
drop trigger write_comment_person_of_message on item_person_mentions;
drop trigger write_comment_attempt_of_message on message_deliveries;
drop trigger write_message_attempt_of_comment on comment_deliveries;
drop trigger delete_message_of_comment on comments;
drop trigger write_comment_dismissal_of_message on user_agent_thread_dismissed;
drop trigger write_comment_send_key_of_message on message_send_request_keys;
drop trigger write_comment_source_of_message on going_request_posts;
drop trigger name_question_comment_of_message on ask_rewrites;
create or replace function user_threads_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_root uuid := new.id;
  v_parent uuid := new.in_reply_to;
  v_depth integer := 0;
begin
  if new.issue_key is null then
    return null;
  end if;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform user_threads_record(
    v_root, 'message', new.author->>'kind', new.author->>'id', new.created_at, new.id, true,
    new.issue_key, null
  );
  return null;
end;
$$;
drop function write_comment_of_message(), write_comment_history_of_message(), write_comment_person_of_message(),
  write_comment_attempt_of_message(), write_message_attempt_of_comment(), delete_message_of_comment(),
  write_comment_dismissal_of_message(), write_comment_send_key_of_message(), write_comment_source_of_message(),
  name_question_comment_of_message(), comment_message_delete(uuid, timestamptz, jsonb),
  message_comment_delete(uuid, timestamptz, jsonb), message_comments_make(uuid[]),
  message_retry_mention_added(uuid, timestamptz), message_thread_session(uuid), message_thread_head(uuid),
  message_bridge_enter();
drop table comment_block_texts_owed;
delete from public.schema_migrations where version in (20261230200104, 20261230200120);
