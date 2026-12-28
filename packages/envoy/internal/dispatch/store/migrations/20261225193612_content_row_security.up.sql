-- Stored content keys are stamped and propagated only after all protection columns exist.
set local lock_timeout = '500ms';
lock table "public"."artifacts",
  "public"."agent_sessions",
  "public"."answer_agreements",
  "public"."artifact_deletions",
  "public"."artifact_retirements",
  "public"."artifact_reviews",
  "public"."artifact_version_counts",
  "public"."artifact_version_forms",
  "public"."artifact_versions",
  "public"."ask_block_state",
  "public"."ask_block_texts",
  "public"."ask_blocks",
  "public"."ask_followers",
  "public"."ask_rewrites",
  "public"."asks",
  "public"."broadcasts",
  "public"."check_result_retractions",
  "public"."check_results",
  "public"."check_state_serials",
  "public"."check_state_sets",
  "public"."check_states",
  "public"."comment_block_state",
  "public"."comment_block_texts",
  "public"."comment_blocks",
  "public"."comment_deliveries",
  "public"."comment_fallback_copies",
  "public"."comment_list_marks",
  "public"."comment_mentions",
  "public"."comment_thread_follows",
  "public"."comment_watermarks",
  "public"."comments",
  "public"."components",
  "public"."decision_keeps",
  "public"."definitions",
  "public"."delivery_intents",
  "public"."design_gate_changes",
  "public"."design_gate_publications",
  "public"."design_gates",
  "public"."doc_ask_block_authors",
  "public"."doc_checkpoints",
  "public"."doc_closed_edit_sources",
  "public"."doc_conditional_edit_queue",
  "public"."doc_guarded_ranges",
  "public"."doc_pending_authors",
  "public"."doc_refused_clients",
  "public"."doc_retired_clients",
  "public"."doc_snapshots",
  "public"."document_block_texts",
  "public"."document_blocks",
  "public"."document_edit_notices",
  "public"."document_indexed_versions",
  "public"."document_search",
  "public"."embedding_issue_sources",
  "public"."event_write_ids",
  "public"."file_text",
  "public"."going_events",
  "public"."going_plan_landings",
  "public"."going_plan_rows",
  "public"."going_plans",
  "public"."going_request_posts",
  "public"."going_request_sources",
  "public"."going_requests",
  "public"."going_run_events",
  "public"."going_run_steps",
  "public"."going_runs",
  "public"."handoffs",
  "public"."issue_component_members",
  "public"."issue_components",
  "public"."issue_external_links",
  "public"."issue_facts",
  "public"."issue_filings",
  "public"."issue_links",
  "public"."issue_role_holders",
  "public"."issue_role_session_holders",
  "public"."issue_task_progress_rules",
  "public"."item_person_mentions",
  "public"."kept_delivery_expiries",
  "public"."message_block_state",
  "public"."message_blocks",
  "public"."message_deliveries",
  "public"."message_send_request_keys",
  "public"."messages",
  "public"."outbox_role_copy_expiries",
  "public"."post_body_history",
  "public"."project_access_changes",
  "public"."push_waits",
  "public"."reference_excerpt_freshness",
  "public"."reference_excerpt_owed",
  "public"."request_key_steps",
  "public"."request_keys",
  "public"."route_roster",
  "public"."search_text_versions",
  "public"."search_text_versions_spec",
  "public"."session_owners",
  "public"."session_titles",
  "public"."user_agent_pin",
  "public"."user_agent_read",
  "public"."user_agent_reply_read",
  "public"."user_agent_state",
  "public"."user_agent_thread_dismissed",
  "public"."user_ask_snooze",
  "public"."user_document_reads",
  "public"."user_issue_state",
  "public"."user_threads",
  "public"."word_questions"
  in share row exclusive mode nowait;
create or replace function public.comment_watermarks_guard() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        raise exception 'a comment list''s watermark is never deleted';
    end if;
    if new.seq = old.seq and new.issue_key is not distinct from old.issue_key and new.artifact_id is not distinct from old.artifact_id
        and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1) then
        return new;
    end if;
    if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id then
        raise exception 'a comment list''s watermark only rises, and keeps its list';
    end if;
    return new;
end
$$;
revoke all on function public.comment_watermarks_guard() from public;

create or replace function public.comment_list_marks_guard() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        raise exception 'a comment''s mark is never deleted';
    end if;
    if new.seq = old.seq and new.issue_key is not distinct from old.issue_key and new.artifact_id is not distinct from old.artifact_id
        and new.comment_id = old.comment_id and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1) then
        return new;
    end if;
    if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id
        or new.comment_id <> old.comment_id then
        raise exception 'a comment''s mark only rises, and keeps its list and its comment';
    end if;
    return new;
end
$$;
revoke all on function public.comment_list_marks_guard() from public;
create or replace function public.comments_watermark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and not ((to_jsonb(old) - array['project_key']::text[]) is distinct from (to_jsonb(new) - array['project_key']::text[])) then return null; end if;
  if tg_op <> 'INSERT' then
    perform public.comment_list_mark(old.issue_key, old.artifact_id, old.id);
  end if;
  if tg_op <> 'DELETE' then
    perform public.comment_list_mark(new.issue_key, new.artifact_id, new.id);
  end if;
  return null;
end
$$;
revoke all on function public.comments_watermark() from public;
alter function public.comment_list_mark_scope(uuid[]) security definer;
alter function public.comment_list_mark_scope(uuid[]) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comment_list_mark_scope(uuid[]) from public, dispatch_row_limited, dispatch_app;
alter function public.comment_list_mark_below(uuid[]) security definer;
alter function public.comment_list_mark_below(uuid[]) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comment_list_mark_below(uuid[]) from public, dispatch_row_limited, dispatch_app;
alter function public.comment_list_mark_document(uuid,text) security definer;
alter function public.comment_list_mark_document(uuid,text) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comment_list_mark_document(uuid,text) from public, dispatch_row_limited, dispatch_app;
alter function public.comments_scope_marks() security definer;
alter function public.comments_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comments_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.asks_scope_marks() security definer;
alter function public.asks_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.asks_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.messages_scope_marks() security definer;
alter function public.messages_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.messages_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.artifacts_scope_marks() security definer;
alter function public.artifacts_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.artifacts_scope_marks() from public, dispatch_row_limited, dispatch_app;
alter function public.graph_nodes_scope_marks() security definer;
alter function public.graph_nodes_scope_marks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.graph_nodes_scope_marks() from public, dispatch_row_limited, dispatch_app;
create or replace function public.comment_side_table_watermark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  written uuid[] := array[]::uuid[];
  written_comment uuid;
  list record;
begin
  if tg_op = 'UPDATE' and ((tg_table_name = 'comment_mentions' and not ((to_jsonb(old) - array['project_key']::text[]) is distinct from (to_jsonb(new) - array['project_key']::text[]))) or (tg_table_name = 'comment_deliveries' and not ((to_jsonb(old) - array['project_key', 'target_project_keys', 'target_owner_required', 'target_parties', 'copied_project_keys', 'copied_owner_required', 'copied_parties']::text[]) is distinct from (to_jsonb(new) - array['project_key', 'target_project_keys', 'target_owner_required', 'target_parties', 'copied_project_keys', 'copied_owner_required', 'copied_parties']::text[])))) then return null; end if;
  if tg_op <> 'INSERT' then
    written := written || old.comment_id;
  end if;
  if tg_op <> 'DELETE' then
    written := written || new.comment_id;
  end if;
  foreach written_comment in array written loop
    for list in select c.issue_key, c.artifact_id from public.comments c where c.id = written_comment loop
      perform public.comment_list_mark(list.issue_key, list.artifact_id, written_comment);
    end loop;
  end loop;
  return null;
end
$$;
revoke all on function public.comment_side_table_watermark() from public;
create or replace trigger zz_row_security_stamp before insert or update of "first_at", "id", "owner", "parties", "person", "project_key", "seen_before" on public.agent_sessions for each row execute function public.agent_sessions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.agent_sessions for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.agent_sessions_row_security_stamp();
create or replace trigger agent_sessions_first_use before insert on public.agent_sessions for each row execute function public.agent_sessions_first_use();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.answer_agreements for each row execute function public.answer_agreements_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.answer_agreements for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.answer_agreements_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "subject_project" on public.artifact_deletions for each row execute function public.artifact_deletions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifact_deletions for each row when ((old.subject_project is null and old.owner is null) and (new.subject_project is null and new.owner is null)) execute function public.artifact_deletions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.artifact_retirements for each row execute function public.artifact_retirements_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifact_retirements for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.artifact_retirements_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "actor", "artifact_id", "owner", "parties", "project_key", "recipient_project", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.artifact_reviews for each row execute function public.artifact_reviews_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifact_reviews for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.artifact_reviews_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.artifact_version_counts for each row execute function public.artifact_version_counts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifact_version_counts for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.artifact_version_counts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "owner", "parties", "project_key", "version_id" on public.artifact_version_forms for each row execute function public.artifact_version_forms_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifact_version_forms for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.artifact_version_forms_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "authors", "number", "owner", "parties", "project_key", "recipient_project", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.artifact_versions for each row execute function public.artifact_versions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifact_versions for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.artifact_versions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "created_by", "id", "issue_key", "name", "owner", "parties", "project_key", "recipient_project", "session_id", "subject_project", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.artifacts for each row execute function public.artifacts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.artifacts for each row when ((old.subject_project is null and old.owner is null) and (new.subject_project is null and new.owner is null)) execute function public.artifacts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.ask_block_state for each row execute function public.ask_block_state_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ask_block_state for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.ask_block_state_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.ask_block_texts for each row execute function public.ask_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ask_block_texts for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.ask_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.ask_blocks for each row execute function public.ask_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ask_blocks for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.ask_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.ask_followers for each row execute function public.ask_followers_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ask_followers for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.ask_followers_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.ask_rewrites for each row execute function public.ask_rewrites_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.ask_rewrites for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.ask_rewrites_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "issue_key", "project_key" on public.asks for each row execute function public.asks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.asks for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.asks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "author", "body", "copied_owner_required", "copied_parties", "copied_project_keys", "id", "owner", "parties", "project_key", "recipient_project", "target_owner_required", "target_parties", "target_project_keys", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.broadcasts for each row execute function public.broadcasts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.broadcasts for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.broadcasts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "project_key", "result_id", "target_owner_required", "target_parties", "target_project_keys" on public.check_result_retractions for each row execute function public.check_result_retractions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.check_result_retractions for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.check_result_retractions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "carried_from", "check_artifact_id", "check_block_id", "check_issue_key", "copied_owner_required", "copied_parties", "copied_project_keys", "created_at", "event_seq", "id", "issue_key", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.check_results for each row execute function public.check_results_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.check_results for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.check_results_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.check_state_serials for each row execute function public.check_state_serials_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.check_state_serials for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.check_state_serials_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "check_artifact_id", "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "project_key", "target_owner_required", "target_parties", "target_project_key" on public.check_state_sets for each row execute function public.check_state_sets_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.check_state_sets for each row when (((old.project_key is null) or old.target_project_key is null) and ((new.project_key is null) or new.target_project_key is null)) execute function public.check_state_sets_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "check_artifact_id", "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "project_key", "target_owner_required", "target_parties", "target_project_key" on public.check_states for each row execute function public.check_states_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.check_states for each row when (((old.project_key is null) or old.target_project_key is null) and ((new.project_key is null) or new.target_project_key is null)) execute function public.check_states_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "project_key" on public.comment_block_state for each row execute function public.comment_block_state_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_block_state for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_block_state_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "project_key" on public.comment_block_texts for each row execute function public.comment_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_block_texts for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "project_key" on public.comment_blocks for each row execute function public.comment_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_blocks for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "error", "error_author", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.comment_deliveries for each row execute function public.comment_deliveries_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_deliveries for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.comment_deliveries_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "project_key" on public.comment_fallback_copies for each row execute function public.comment_fallback_copies_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_fallback_copies for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_fallback_copies_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "issue_key", "project_key" on public.comment_list_marks for each row execute function public.comment_list_marks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_list_marks for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_list_marks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "project_key" on public.comment_mentions for each row execute function public.comment_mentions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_mentions for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_mentions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "project_key" on public.comment_thread_follows for each row execute function public.comment_thread_follows_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_thread_follows for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_thread_follows_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "issue_key", "project_key" on public.comment_watermarks for each row execute function public.comment_watermarks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comment_watermarks for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comment_watermarks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "issue_key", "project_key" on public.comments for each row execute function public.comments_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.comments for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.comments_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "kept_by", "owner", "parties", "project_key", "recipient_project", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.decision_keeps for each row execute function public.decision_keeps_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.decision_keeps for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.decision_keeps_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "ask_id", "owner", "parties", "person", "project", "recipient_project", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.definitions for each row execute function public.definitions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.definitions for each row when ((old.project is null and old.owner is null) and (new.project is null and new.owner is null)) execute function public.definitions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "post_id", "post_kind", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.delivery_intents for each row execute function public.delivery_intents_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.delivery_intents for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.delivery_intents_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue", "project_key" on public.design_gate_changes for each row execute function public.design_gate_changes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.design_gate_changes for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.design_gate_changes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue", "project_key" on public.design_gate_publications for each row execute function public.design_gate_publications_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.design_gate_publications for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.design_gate_publications_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue", "project_key" on public.design_gates for each row execute function public.design_gates_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.design_gates for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.design_gates_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_ask_block_authors for each row execute function public.doc_ask_block_authors_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_ask_block_authors for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_ask_block_authors_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_checkpoints for each row execute function public.doc_checkpoints_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_checkpoints for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_checkpoints_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_closed_edit_sources for each row execute function public.doc_closed_edit_sources_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_closed_edit_sources for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_closed_edit_sources_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_conditional_edit_queue for each row execute function public.doc_conditional_edit_queue_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_conditional_edit_queue for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_conditional_edit_queue_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_guarded_ranges for each row execute function public.doc_guarded_ranges_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_guarded_ranges for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_guarded_ranges_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_pending_authors for each row execute function public.doc_pending_authors_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_pending_authors for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_pending_authors_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_refused_clients for each row execute function public.doc_refused_clients_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_refused_clients for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_refused_clients_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_retired_clients for each row execute function public.doc_retired_clients_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_retired_clients for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_retired_clients_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.doc_snapshots for each row execute function public.doc_snapshots_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.doc_snapshots for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.doc_snapshots_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key", "version" on public.document_block_texts for each row execute function public.document_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_block_texts for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_block_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.document_blocks for each row execute function public.document_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_blocks for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.document_edit_notices for each row execute function public.document_edit_notices_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_edit_notices for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_edit_notices_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key", "version" on public.document_indexed_versions for each row execute function public.document_indexed_versions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_indexed_versions for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_indexed_versions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.document_search for each row execute function public.document_search_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.document_search for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.document_search_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "key", "project_key" on public.embedding_issue_sources for each row execute function public.embedding_issue_sources_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.embedding_issue_sources for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.embedding_issue_sources_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.event_write_ids for each row execute function public.event_write_ids_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.event_write_ids for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.event_write_ids_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.file_text for each row execute function public.file_text_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.file_text for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.file_text_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "data", "name", "owner", "parties", "project_key", "request_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_events for each row execute function public.going_events_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_events for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_events_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "plan", "project_key", "row", "run_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_plan_landings for each row execute function public.going_plan_landings_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_plan_landings for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_plan_landings_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "plan", "project_key", "run_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_plan_rows for each row execute function public.going_plan_rows_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_plan_rows for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_plan_rows_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "project_key", "run_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_plans for each row execute function public.going_plans_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_plans for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_plans_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "request_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_request_posts for each row execute function public.going_request_posts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_request_posts for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_request_posts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "item_id", "kind", "owner", "parties", "project_key", "request_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_request_sources for each row execute function public.going_request_sources_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_request_sources for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_request_sources_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "author", "copied_owner_required", "copied_parties", "copied_project_keys", "id", "owner", "parties", "project", "project_key", "recipient_project", "target_owner_required", "target_parties", "target_project_keys", "words", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.going_requests for each row execute function public.going_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_requests for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "data", "name", "owner", "parties", "project_key", "run_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_run_events for each row execute function public.going_run_events_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_run_events for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_run_events_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "project_key", "run_id", "target_owner_required", "target_parties", "target_project_keys" on public.going_run_steps for each row execute function public.going_run_steps_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_run_steps for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_run_steps_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "author_login", "context", "continues", "copied_owner_required", "copied_parties", "copied_project_keys", "issues", "owner", "parties", "project_key", "recipient_project", "target_owner_required", "target_parties", "target_project_keys", "words", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.going_runs for each row execute function public.going_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.going_runs for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.going_runs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.handoffs for each row execute function public.handoffs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.handoffs for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.handoffs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_component_members for each row execute function public.issue_component_members_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_component_members for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_component_members_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_components for each row execute function public.issue_components_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_components for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_components_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_external_links for each row execute function public.issue_external_links_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_external_links for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_external_links_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "project_key", "root_key", "target_owner_required", "target_parties", "target_project_keys" on public.issue_facts for each row execute function public.issue_facts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_facts for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.issue_facts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "filer_issue", "issue_key", "project_key", "root_key", "target_owner_required", "target_parties", "target_project_keys" on public.issue_filings for each row execute function public.issue_filings_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_filings for each row when (((old.project_key is null) or old.target_project_keys is null) and ((new.project_key is null) or new.target_project_keys is null)) execute function public.issue_filings_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "project_key", "target_key", "target_owner_required", "target_parties", "target_project_key" on public.issue_links for each row execute function public.issue_links_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_links for each row when (((old.project_key is null) or old.target_project_key is null) and ((new.project_key is null) or new.target_project_key is null)) execute function public.issue_links_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_role_holders for each row execute function public.issue_role_holders_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_role_holders for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_role_holders_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_role_session_holders for each row execute function public.issue_role_session_holders_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_role_session_holders for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_role_session_holders_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.issue_task_progress_rules for each row execute function public.issue_task_progress_rules_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.issue_task_progress_rules for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.issue_task_progress_rules_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.item_person_mentions for each row execute function public.item_person_mentions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.item_person_mentions for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.item_person_mentions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "owner", "parties", "post_id", "post_kind", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.kept_delivery_expiries for each row execute function public.kept_delivery_expiries_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.kept_delivery_expiries for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.kept_delivery_expiries_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.message_block_state for each row execute function public.message_block_state_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.message_block_state for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.message_block_state_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.message_blocks for each row execute function public.message_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.message_blocks for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.message_blocks_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "error", "error_author", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.message_deliveries for each row execute function public.message_deliveries_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.message_deliveries for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.message_deliveries_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.message_send_request_keys for each row execute function public.message_send_request_keys_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.message_send_request_keys for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.message_send_request_keys_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "author", "body", "copied_owner_required", "copied_parties", "copied_project_keys", "in_reply_to", "issue_key", "owner", "parties", "project_key", "recipient_decided", "recipient_person", "recipient_project", "replies_to_block", "replies_to_quote", "target", "target_owner_required", "target_parties", "target_project_keys", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.messages for each row execute function public.messages_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.messages for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.messages_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "event_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.outbox_role_copy_expiries for each row execute function public.outbox_role_copy_expiries_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.outbox_role_copy_expiries for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.outbox_role_copy_expiries_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "body", "comment_id", "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.post_body_history for each row execute function public.post_body_history_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.post_body_history for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.post_body_history_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "event_id", "project_key" on public.project_access_changes for each row execute function public.project_access_changes_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.project_access_changes for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.project_access_changes_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.push_waits for each row execute function public.push_waits_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.push_waits for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.push_waits_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.reference_excerpt_freshness for each row execute function public.reference_excerpt_freshness_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.reference_excerpt_freshness for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.reference_excerpt_freshness_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "owner", "parties", "project_key" on public.reference_excerpt_owed for each row execute function public.reference_excerpt_owed_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.reference_excerpt_owed for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.reference_excerpt_owed_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "entry", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.request_key_steps for each row execute function public.request_key_steps_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.request_key_steps for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.request_key_steps_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "idempotency_key", "login", "owner", "parties", "recovery", "source_id", "source_relation", "subject_project", "target_owner_required", "target_parties", "target_project_keys" on public.request_keys for each row execute function public.request_keys_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.request_keys for each row when (((old.subject_project is null and old.owner is null) or old.target_project_keys is null) and ((new.subject_project is null and new.owner is null) or new.target_project_keys is null)) execute function public.request_keys_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "owner", "parties", "project_key" on public.route_roster for each row execute function public.route_roster_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.route_roster for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.route_roster_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "id", "kind", "project_key", "subject_project", "target_owner_required", "target_parties", "target_project_keys" on public.search_text_versions for each row execute function public.search_text_versions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.search_text_versions for each row when (((old.subject_project is null) or old.target_project_keys is null) and ((new.subject_project is null) or new.target_project_keys is null)) execute function public.search_text_versions_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "event_seq", "id", "project_key" on public.search_text_versions_spec for each row execute function public.search_text_versions_spec_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.search_text_versions_spec for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.search_text_versions_spec_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "owner", "parties", "project_key", "session_id" on public.session_owners for each row execute function public.session_owners_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.session_owners for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.session_owners_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "owner", "parties", "project_key", "recipient_project", "session_id", "title", "titled_at", "writer_actor", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.session_titles for each row execute function public.session_titles_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.session_titles for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.session_titles_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "login", "owner", "parties", "project_key" on public.user_agent_pin for each row execute function public.user_agent_pin_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_agent_pin for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.user_agent_pin_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "login", "owner", "parties", "project_key" on public.user_agent_read for each row execute function public.user_agent_read_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_agent_read for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.user_agent_read_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "login", "owner", "parties", "project_key" on public.user_agent_reply_read for each row execute function public.user_agent_reply_read_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_agent_reply_read for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.user_agent_reply_read_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "login", "owner", "parties", "project_key" on public.user_agent_state for each row execute function public.user_agent_state_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_agent_state for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.user_agent_state_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "message_id", "owner", "parties", "project_key", "target_owner_required", "target_parties", "target_project_keys" on public.user_agent_thread_dismissed for each row execute function public.user_agent_thread_dismissed_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_agent_thread_dismissed for each row when (((old.project_key is null and old.owner is null) or old.target_project_keys is null) and ((new.project_key is null and new.owner is null) or new.target_project_keys is null)) execute function public.user_agent_thread_dismissed_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "project_key" on public.user_ask_snooze for each row execute function public.user_ask_snooze_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_ask_snooze for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.user_ask_snooze_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "login", "owner", "parties", "project_key", "recipient_project", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.user_document_reads for each row execute function public.user_document_reads_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_document_reads for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.user_document_reads_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.user_issue_state for each row execute function public.user_issue_state_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_issue_state for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.user_issue_state_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "kind", "login", "owner", "parties", "project_key", "subject_project", "target_owner_required", "target_parties", "target_project_keys", "thread_id" on public.user_threads for each row execute function public.user_threads_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_threads for each row when (((old.subject_project is null and old.owner is null) or old.target_project_keys is null) and ((new.subject_project is null and new.owner is null) or new.target_project_keys is null)) execute function public.user_threads_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "event_id", "owner", "parties", "person", "project", "source", "target_owner_required", "target_parties", "target_project_keys", "text_key" on public.word_questions for each row execute function public.word_questions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.word_questions for each row when (((old.project is null and old.owner is null) or old.target_project_keys is null) and ((new.project is null and new.owner is null) or new.target_project_keys is null)) execute function public.word_questions_row_security_stamp();
create or replace trigger zz_row_security_propagate after insert or update on public.agent_sessions for each row execute function public.agent_sessions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.artifact_versions for each row execute function public.artifact_versions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.artifacts for each row execute function public.artifacts_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.asks for each row execute function public.asks_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.check_results for each row execute function public.check_results_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.comments for each row execute function public.comments_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.components for each row execute function public.components_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.definitions for each row execute function public.definitions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_plan_rows for each row execute function public.going_plan_rows_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_plans for each row execute function public.going_plans_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_request_posts for each row execute function public.going_request_posts_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_requests for each row execute function public.going_requests_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_runs for each row execute function public.going_runs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.handoffs for each row execute function public.handoffs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.messages for each row execute function public.messages_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.request_key_steps for each row execute function public.request_key_steps_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.search_text_versions for each row execute function public.search_text_versions_row_security_propagate();
