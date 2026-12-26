-- Named operator grants follow the policies that protect their rows.
set local lock_timeout = '500ms';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."ask_block_refs" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."block_refs" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project", "copied_reader_people") on "public"."broadcasts" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."comment_block_refs" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."delivery_intents" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."embedding_window_states" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."embeddings" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project", "copied_reader_people") on "public"."events" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."going_events" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."going_request_posts" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."going_request_sources" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project", "copied_reader_people") on "public"."going_requests" to dispatch_reader;
    grant select ("subject_project", "owner", "subject_parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."graph_nodes" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."graph_tuples" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."item_person_mentions" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."kept_delivery_expiries" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."message_block_refs" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."message_block_state" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."message_blocks" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."message_deliveries" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."message_send_request_keys" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project", "copied_reader_people") on "public"."messages" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."outbox_role_copy_expiries" to dispatch_reader;
    grant select ("project_key", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."outbox_role_undelivered_notes" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."post_body_history" to dispatch_reader;
    grant select ("project_key", "reader_person", "copied_reader_people") on "public"."project_access_changes" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."refs" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."request_keys" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."search_items" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "reader_person", "copied_reader_people") on "public"."search_term_queue" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."user_agent_thread_dismissed" to dispatch_reader;
    grant select ("subject_project", "owner", "parties", "reader_person", "copied_reader_people") on "public"."user_threads" to dispatch_reader;
    grant select ("project", "owner", "parties", "reader_person", "copied_reader_people") on "public"."word_questions" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."workflow_tuples" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."write_suggestions" to dispatch_reader;
  end if;
end
$$;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (undelivered_role, undelivered_event_ids) on public.messages to dispatch_reader;
  end if;
end
$$;
insert into public.backlink_pending (kind, key) values ('everything', '');
