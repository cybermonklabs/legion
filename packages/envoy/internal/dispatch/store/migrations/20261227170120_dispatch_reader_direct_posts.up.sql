-- 20261227170120_dispatch_reader_direct_posts.up.sql
--
-- Grants the operators' read role, dispatch_reader, the columns and the tables that the migrations
-- of the direct posts add. The role reads a message's body and a comment's body already, so it
-- reads no text here that it could not read there: comment_block_texts_owed.blocks holds the texts
-- of a body that waits to be recorded.
--
-- A database whose earlier migrations made no such role grants nothing. A grant takes no lock that a
-- read or a write of the table waits on, and no build reads the role's grants, so a rollback keeps
-- them until the .down.sql of each table or column drops what they are on.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (direct_session_id, broadcast_id, broadcast_position, carried_role, moved)
    on comments to dispatch_reader;
  grant select (accepted_at, accepted_as, urgency, connected_only, withdrawn_at, command_outcome,
      command_outcome_at, queues_unknown_session)
    on comment_deliveries to dispatch_reader;
  grant select (comment_relay_first_tried_at, direct_post_form) on delivery_intents to
    dispatch_reader;
  grant select (question_comment) on ask_rewrites to dispatch_reader;
  grant select (comment_id) on outbox_role_undelivered_notes to dispatch_reader;
  grant select (reads_no_message_table) on server_build_announcements to dispatch_reader;
  grant select (comment_id) on comment_acceptances to dispatch_reader;
  grant select (comment_id, send_request_key) on comment_send_request_keys to dispatch_reader;
  grant select (comment_id, login, dismissed_at) on user_agent_comment_thread_dismissed to
    dispatch_reader;
  grant select (comment_id, moved_at) on comment_owner_moves to dispatch_reader;
  grant select (singleton, direct_session_id, created_at, id) on comment_parties_cursor to
    dispatch_reader;
  grant select (singleton, step, cursor, done, windows_cursor) on moved_posts_copy to
    dispatch_reader;
  grant select (comment_id, revision, body_sha256, blocks) on comment_block_texts_owed to
    dispatch_reader;
end
$$;
