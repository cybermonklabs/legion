-- Delivery operations keep server-owned records behind their declared request boundaries.
create or replace function public.agent_sessions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'session' and p.id = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'session' and p.id = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.agent_sessions held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'session' and p.id = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'session' and p.id = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.session_owners t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.session_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
  if (new.id is distinct from old.id) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'session' and p.id = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id);
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'session' and p.id = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.session_owners t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.session_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'session' and p.id = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'session' and p.id = t.suggested_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.agent_sessions_row_security_propagate() from public;
create or replace function public.artifact_versions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.artifact_id is distinct from old.artifact_id or new.id is distinct from old.id or new.number is distinct from old.number) then return null; end if;
  perform 1 from public.artifact_versions held where held.ctid = new.ctid for update;
update public.artifact_version_forms t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.version_id;
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
  if (new.artifact_id is distinct from old.artifact_id or new.id is distinct from old.id or new.number is distinct from old.number) then
update public.artifact_version_forms t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.version_id;
update public.artifacts t set "subject_project" = t."subject_project" from (select (old).*) p where p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id);
  end if;
end if;

return null;
end
$$;
revoke all on function public.artifact_versions_row_security_propagate() from public;
create or replace function public.artifacts_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.ref_key is distinct from old.ref_key or new.session_id is distinct from old.session_id) then return null; end if;
  perform 1 from public.artifacts held where held.ctid = new.ctid for update;
update public.artifact_deletions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.artifact_retirements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.artifact_reviews t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.artifact_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.decision_keeps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_block_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_edit_notices t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.document_search t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
update public.file_text t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id);
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.question_document_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.question_version_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'document' and p.id::text = t.id;
update public.user_document_reads t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.source_artifact_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1);
  if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.ref_key is distinct from old.ref_key or new.session_id is distinct from old.session_id) then
update public.artifact_deletions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.artifact_retirements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.artifact_reviews t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.artifact_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.asks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.check_results t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
update public.check_state_sets t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
update public.check_states t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.comment_watermarks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.comments t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.decision_keeps t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.document_block_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.document_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.document_edit_notices t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.document_search t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1);
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
update public.file_text t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id);
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1);
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.question_document_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.question_version_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id);
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1);
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'document' and p.id::text = t.id;
update public.user_document_reads t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id);
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1);
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.source_artifact_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id);
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1);
  end if;
end if;

return null;
end
$$;
revoke all on function public.artifacts_row_security_propagate() from public;
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
update public.answer_agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.ask_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'ask' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.source_ask_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
  if (new.id is distinct from old.id) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.ask_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.ask_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.ask_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.ask_followers t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.ask_rewrites t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.ask_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.push_waits t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'ask' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id = t.thread_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'ask' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.source_ask_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'ask' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
  end if;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;
create or replace function public.check_results_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.check_results held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.check_result_retractions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.result_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'result' and p.id::text = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'result' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
  if (new.id is distinct from old.id) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.check_result_retractions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.result_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'result' and p.id::text = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'result' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'result' and p.id::text = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.check_results_row_security_propagate() from public;
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'comment' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id = t.thread_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
  if (new.id is distinct from old.id) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.comment_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.comment_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.comment_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind = 'comment' and p.id = t.post_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'comment' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id = t.thread_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'comment' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'comment' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
  end if;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace function public.components_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.components held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'component' and p.project_key || '/' || p.id = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id;
  if (new.id is distinct from old.id or new.project_key is distinct from old.project_key) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'component' and p.project_key || '/' || p.id = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'component' and p.project_key || '/' || p.id = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'component' and p.project_key || '/' || p.id = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'component' and p.project_key || '/' || p.id = t.suggested_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.components_row_security_propagate() from public;
create or replace function public.definitions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project is distinct from old.project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.definitions held where held.ctid = new.ctid for update;
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'define' and 'define:' || p.id::text = t.text_key;
  if (new.id is distinct from old.id) then
update public.word_questions t set "project" = t."project" from (select (old).*) p where t.source = 'define' and 'define:' || p.id::text = t.text_key;
  end if;
end if;

return null;
end
$$;
revoke all on function public.definitions_row_security_propagate() from public;
create or replace function public.delivery_pull_requests_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.delivery_pull_requests held where held.ctid = new.ctid for update;
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
  if (new.number is distinct from old.number or new.repo is distinct from old.repo) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
  end if;
end if;

return null;
end
$$;
revoke all on function public.delivery_pull_requests_row_security_propagate() from public;
create or replace function public.delivery_runs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.delivery_runs held where held.ctid = new.ctid for update;
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref;
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.run_id = t.run_id;
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id;
  if (new.repo is distinct from old.repo or new.run_id is distinct from old.run_id) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref;
update public.delivery_run_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
update public.delivery_run_warnings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.run_id = t.run_id;
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.delivery_runs_row_security_propagate() from public;
create or replace function public.events_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.events held where held.ctid = new.ctid for update;
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
update public.project_access_changes t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'event' and p.id = t.event_id;
  if (new.id is distinct from old.id) then
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
update public.project_access_changes t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
update public.word_questions t set "project" = t."project" from (select (old).*) p where t.source = 'event' and p.id = t.event_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.events_row_security_propagate() from public;
create or replace function public.going_plan_rows_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.plan is distinct from old.plan or new.row is distinct from old.row or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.going_plan_rows held where held.ctid = new.ctid for update;
update public.going_plan_landings t set "project_key" = t."project_key" from (select (new).*) p where p.run_id = t.run_id and p.plan = t.plan and p.row = t.row;
  if (new.plan is distinct from old.plan or new.row is distinct from old.row or new.run_id is distinct from old.run_id) then
update public.going_plan_landings t set "project_key" = t."project_key" from (select (old).*) p where p.run_id = t.run_id and p.plan = t.plan and p.row = t.row;
  end if;
end if;

return null;
end
$$;
revoke all on function public.going_plan_rows_row_security_propagate() from public;
create or replace function public.going_plans_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.plan is distinct from old.plan or new.run_id is distinct from old.run_id) then return null; end if;
  perform 1 from public.going_plans held where held.ctid = new.ctid for update;
update public.going_plan_rows t set "project_key" = t."project_key" from (select (new).*) p where p.run_id = t.run_id and p.plan = t.plan;
  if (new.plan is distinct from old.plan or new.run_id is distinct from old.run_id) then
update public.going_plan_rows t set "project_key" = t."project_key" from (select (old).*) p where p.run_id = t.run_id and p.plan = t.plan;
  end if;
end if;

return null;
end
$$;
revoke all on function public.going_plans_row_security_propagate() from public;
create or replace function public.going_request_posts_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.request_id is distinct from old.request_id) then return null; end if;
  perform 1 from public.going_request_posts held where held.ctid = new.ctid for update;

  if (new.request_id is distinct from old.request_id) then
update public.going_requests p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.request_id;
  end if;
end if;
update public.going_requests p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.request_id;
return null;
end
$$;
revoke all on function public.going_request_posts_row_security_propagate() from public;
create or replace function public.going_requests_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.going_requests held where held.ctid = new.ctid for update;
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.request_id;
  if (new.id is distinct from old.id) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.request_id;
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.request_id;
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.request_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.going_requests_row_security_propagate() from public;
create or replace function public.going_runs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.going_runs held where held.ctid = new.ctid for update;
update public.going_plans t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
update public.going_run_events t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
update public.going_run_steps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.run_id;
  if (new.id is distinct from old.id) then
update public.going_plans t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.run_id;
update public.going_run_events t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.run_id;
update public.going_run_steps t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.run_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.going_runs_row_security_propagate() from public;
create or replace function public.graph_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.subject_parties is distinct from old.subject_parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.graph_nodes held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id;
  if (new.id is distinct from old.id or new.kind is distinct from old.kind) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.from_kind when 'lens_block' then 'block' else t.from_kind end and p.id = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.graph_nodes_row_security_propagate() from public;
create or replace function public.handoffs_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.handoffs held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'handoff' and p.id::text = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'handoff' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id;
  if (new.id is distinct from old.id) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'handoff' and p.id::text = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'handoff' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'handoff' and p.id::text = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'handoff' and p.id::text = t.suggested_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.handoffs_row_security_propagate() from public;
create or replace function public.issues_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.key is distinct from old.key) then return null; end if;
  perform 1 from public.issues held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.check_issue_key;
update public.check_state_serials t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind in ('issue_facts', 'issue_filings') and p.key = t.ref;
update public.delivery_pull_requests t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.key = t.issue_key;
update public.design_gate_changes t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue;
update public.design_gate_publications t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue;
update public.design_gates t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue;
update public.embedding_issue_sources t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.key;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'issue' and p.key = t.owner_key;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.event_write_ids t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'issue' and p.key = (t.data ->> 'id');
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'issue' and p.key = t.item_id;
update public.going_runs t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.context ->> 'issue' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.project_key = any(public.dispatch_viewer_projects()));
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.handoffs t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_component_members t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_components t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_external_links t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_facts t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_facts t set "project_key" = t."project_key" from (select (new).*) p where p.key = nullif(t.root_key, '');
update public.issue_filings t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_filings t set "project_key" = t."project_key" from (select (new).*) p where p.key = nullif(t.filer_issue, '');
update public.issue_filings t set "project_key" = t."project_key" from (select (new).*) p where p.key = nullif(t.root_key, '');
update public.issue_links t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_links t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.target_key;
update public.issue_resolved t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_role_holders t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_role_session_holders t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_sessions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.issue_task_progress_rules t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.key = t.body_issue_key;
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.key = t.issue_key;
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.key in (t.lower_issue, t.lender_issue);
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.messages t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.outbox_role_undelivered_notes t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.priority_members t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.priority_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'issue' and p.key = t.from_id;
update public.priority_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.key in (t.from_key, t.to_key);
update public.pull_request_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.key = t.issue_key;
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'issue' and p.key = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.search_coverage_issues t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.key;
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'issue' and p.key = t.id;
update public.user_issue_state t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.issue_key;
update public.workflow_nodes t set "project_key" = t."project_key" from (select (new).*) p where p.key = (select newest.to_id from public.workflow_tuples newest where newest.from_kind = t.kind and newest.from_id = t.id and newest.kind = 'part_of' and newest.to_kind = 'issue' order by newest.seq desc limit 1);
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.source_issue_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.suggested_issue_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'issue' and p.key = t.suggested_id;
  if (new.key is distinct from old.key or new.project_key is distinct from old.project_key) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.asks t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.check_results t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.check_results t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.check_issue_key;
update public.check_state_serials t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.check_state_sets t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.check_states t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.comment_watermarks t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.comments t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind in ('issue_facts', 'issue_filings') and p.key = t.ref;
update public.delivery_pull_requests t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.key = t.issue_key;
update public.design_gate_changes t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue;
update public.design_gate_publications t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue;
update public.design_gates t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue;
update public.embedding_issue_sources t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.key;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'issue' and p.key = t.owner_key;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'issue' and p.key = t.id;
update public.event_write_ids t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'issue' and p.key = (t.data ->> 'id');
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'issue' and p.key = t.item_id;
update public.going_runs t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.context ->> 'issue' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.project_key = any(public.dispatch_viewer_projects()));
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'issue' and p.key = t.id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.handoffs t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_component_members t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_components t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_external_links t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_facts t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_facts t set "project_key" = t."project_key" from (select (old).*) p where p.key = nullif(t.root_key, '');
update public.issue_filings t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_filings t set "project_key" = t."project_key" from (select (old).*) p where p.key = nullif(t.filer_issue, '');
update public.issue_filings t set "project_key" = t."project_key" from (select (old).*) p where p.key = nullif(t.root_key, '');
update public.issue_links t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_links t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.target_key;
update public.issue_resolved t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_role_holders t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_role_session_holders t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_sessions t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.issue_task_progress_rules t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.key = t.body_issue_key;
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.key = t.issue_key;
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.key in (t.lower_issue, t.lender_issue);
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.messages t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.outbox_role_undelivered_notes t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.priority_members t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.priority_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'issue' and p.key = t.from_id;
update public.priority_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.key in (t.from_key, t.to_key);
update public.pull_request_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.key = t.issue_key;
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'issue' and p.key = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.search_coverage_issues t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.key;
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'issue' and p.key = t.id;
update public.user_issue_state t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.issue_key;
update public.workflow_nodes t set "project_key" = t."project_key" from (select (old).*) p where p.key = (select newest.to_id from public.workflow_tuples newest where newest.from_kind = t.kind and newest.from_id = t.id and newest.kind = 'part_of' and newest.to_kind = 'issue' order by newest.seq desc limit 1);
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'issue' and p.key = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.source_issue_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.suggested_issue_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'issue' and p.key = t.suggested_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.issues_row_security_propagate() from public;
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.broadcast_id is distinct from old.broadcast_id or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'message' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id = t.thread_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'message' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
  if (new.broadcast_id is distinct from old.broadcast_id or new.id is distinct from old.id) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id::text = t.item_id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.message_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
update public.message_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'message' and p.id::text = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2);
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id = t.thread_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'message' and p.id::text = t.to_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2);
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'message' and p.id::text = t.suggested_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2);
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
update public.messages p set "project_key" = p."project_key" from (select (old).*) t where p.in_reply_to = t.id;
  end if;
end if;
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
create or replace function public.priority_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.priority_nodes held where held.ctid = new.ctid for update;
update public.priority_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = t.from_kind and p.id = t.from_id;
update public.priority_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = t.to_kind and p.id = t.to_id;
  if (new.id is distinct from old.id or new.kind is distinct from old.kind) then
update public.priority_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = t.from_kind and p.id = t.from_id;
update public.priority_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = t.to_kind and p.id = t.to_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.priority_nodes_row_security_propagate() from public;
create or replace function public.projects_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.key is distinct from old.key) then return null; end if;
  perform 1 from public.projects held where held.ctid = new.ctid for update;
update public.artifacts t set "subject_project" = t."subject_project" from (select (new).*) p where p.key = t.project_key;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind in ('issue_facts', 'issue_filings') and p.key = t.repo;
update public.going_requests t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.project and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects()));
update public.going_runs t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.context ->> 'project' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects()));
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'project' and p.key = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where p.key = t.project_key;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'role' and p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.'));
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.from_kind = 'project' and p.key = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where p.key = t.project_key;
update public.word_questions t set "project" = t."project" from (select (new).*) p where p.key = t.project;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where p.key = t.suggested_project_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'project' and p.key = t.suggested_id;
  if (new.key is distinct from old.key) then
update public.artifacts t set "subject_project" = t."subject_project" from (select (old).*) p where p.key = t.project_key;
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind in ('issue_facts', 'issue_filings') and p.key = t.repo;
update public.going_requests t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.project and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects()));
update public.going_runs t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.context ->> 'project' and (nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any(public.dispatch_viewer_projects()));
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'project' and p.key = t.id;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where p.key = t.project_key;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'role' and p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.'));
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.from_kind = 'project' and p.key = t.from_id;
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where p.key = t.project_key;
update public.word_questions t set "project" = t."project" from (select (old).*) p where p.key = t.project;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where t.to_kind = 'project' and p.key = t.to_id;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where p.key = t.suggested_project_key;
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'project' and p.key = t.suggested_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.projects_row_security_propagate() from public;
create or replace function public.pull_request_heads_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_heads held where held.ctid = new.ctid for update;
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end);
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
  if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.repo is distinct from old.repo) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha));
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end);
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
  end if;
end if;

return null;
end
$$;
revoke all on function public.pull_request_heads_row_security_propagate() from public;
create or replace function public.request_key_steps_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login) then return null; end if;
  perform 1 from public.request_key_steps held where held.ctid = new.ctid for update;
update public.request_keys t set "subject_project" = t."subject_project" from (select (new).*) p where p.login = t.login and p.idempotency_key = t.idempotency_key;
  if (new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login) then
update public.request_keys t set "subject_project" = t."subject_project" from (select (old).*) p where p.login = t.login and p.idempotency_key = t.idempotency_key;
update public.request_keys p set "subject_project" = p."subject_project" from (select (old).*) t where p.login = t.login and p.idempotency_key = t.idempotency_key;
  end if;
end if;
update public.request_keys p set "subject_project" = p."subject_project" from (select (new).*) t where p.login = t.login and p.idempotency_key = t.idempotency_key;
return null;
end
$$;
revoke all on function public.request_key_steps_row_security_propagate() from public;
create or replace function public.search_text_versions_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.event_seq is distinct from old.event_seq or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.search_text_versions held where held.ctid = new.ctid for update;
update public.search_text_versions_spec t set "project_key" = t."project_key" from (select (new).*) p where p.kind = 'issue' and p.id = t.id and p.event_seq = t.event_seq;
  if (new.event_seq is distinct from old.event_seq or new.id is distinct from old.id or new.kind is distinct from old.kind) then
update public.search_text_versions_spec t set "project_key" = t."project_key" from (select (old).*) p where p.kind = 'issue' and p.id = t.id and p.event_seq = t.event_seq;
  end if;
end if;

return null;
end
$$;
revoke all on function public.search_text_versions_row_security_propagate() from public;
create or replace function public.workflow_nodes_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.kind is distinct from old.kind) then return null; end if;
  perform 1 from public.workflow_nodes held where held.ctid = new.ctid for update;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = t.from_kind and p.id = t.from_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.kind = t.to_kind and p.id = t.to_id;
  if (new.id is distinct from old.id or new.kind is distinct from old.kind) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = t.from_kind and p.id = t.from_id;
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where p.kind = t.to_kind and p.id = t.to_id;
  end if;
end if;

return null;
end
$$;
revoke all on function public.workflow_nodes_row_security_propagate() from public;
create or replace function public.workflow_tuples_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
if tg_op = 'INSERT' then

else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then return null; end if;
  perform 1 from public.workflow_tuples held where held.ctid = new.ctid for update;

  if (new.from_id is distinct from old.from_id or new.from_kind is distinct from old.from_kind or new.kind is distinct from old.kind or new.to_kind is distinct from old.to_kind) then
update public.workflow_nodes p set "project_key" = p."project_key" from (select (old).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
  end if;
end if;
update public.workflow_nodes p set "project_key" = p."project_key" from (select (new).*) t where p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue';
return null;
end
$$;
revoke all on function public.workflow_tuples_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.agent_sessions for each row execute function public.agent_sessions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.artifact_versions for each row execute function public.artifact_versions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.artifacts for each row execute function public.artifacts_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.asks for each row execute function public.asks_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.check_results for each row execute function public.check_results_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.comments for each row execute function public.comments_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.components for each row execute function public.components_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.definitions for each row execute function public.definitions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.delivery_pull_requests for each row execute function public.delivery_pull_requests_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.delivery_runs for each row execute function public.delivery_runs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.events for each row execute function public.events_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_plan_rows for each row execute function public.going_plan_rows_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_plans for each row execute function public.going_plans_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_request_posts for each row execute function public.going_request_posts_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_requests for each row execute function public.going_requests_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.going_runs for each row execute function public.going_runs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.graph_nodes for each row execute function public.graph_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.handoffs for each row execute function public.handoffs_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.issues for each row execute function public.issues_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.messages for each row execute function public.messages_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.priority_nodes for each row execute function public.priority_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.projects for each row execute function public.projects_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.pull_request_heads for each row execute function public.pull_request_heads_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.request_key_steps for each row execute function public.request_key_steps_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.search_text_versions for each row execute function public.search_text_versions_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.workflow_nodes for each row execute function public.workflow_nodes_row_security_propagate();
create or replace trigger zz_row_security_propagate after insert or update on public.workflow_tuples for each row execute function public.workflow_tuples_row_security_propagate();
alter view "public"."ci_receipt_uncovered" set (security_invoker = true);
alter view "public"."ci_repair_needs" set (security_invoker = true);
alter table only "public"."delivery_changes_pending" enable row level security;
create policy dispatch_row_security on "public"."delivery_changes_pending" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_changes_pending" using (not (select public.dispatch_request_role()));
alter table only "public"."delivery_session_group_members" enable row level security;
create policy dispatch_row_security on "public"."delivery_session_group_members" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_session_group_members" using (not (select public.dispatch_request_role()));
alter table only "public"."delivery_session_groups" enable row level security;
create policy dispatch_row_security on "public"."delivery_session_groups" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_session_groups" using (not (select public.dispatch_request_role()));
alter table only "public"."delivery_settings" enable row level security;
create policy dispatch_row_security on "public"."delivery_settings" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_settings" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_judgements" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_judgements" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_judgements" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_marks" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_marks" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_marks" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_outcome_claims" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_outcome_claims" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_outcome_claims" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_staging_claims" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_staging_claims" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_staging_claims" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_staging_prefixes" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_staging_prefixes" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_staging_prefixes" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_bot_tree_claims" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_tree_claims" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_tree_claims" using (not (select public.dispatch_request_role()));
alter view "public"."merge_window_current_file_lists" set (security_invoker = true);
alter table only "public"."merge_window_passes" enable row level security;
create policy dispatch_row_security on "public"."merge_window_passes" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_window_passes" using (not (select public.dispatch_request_role()));
alter table only "public"."merge_window_queues" enable row level security;
create policy dispatch_row_security on "public"."merge_window_queues" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_window_queues" using (not (select public.dispatch_request_role()));
alter table only "public"."pull_request_deploys" enable row level security;
create policy dispatch_row_security on "public"."pull_request_deploys" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."pull_request_deploys" using (not (select public.dispatch_request_role()));
alter view "public"."pull_request_serving_window_checks" set (security_invoker = true);
alter table only "public"."pull_request_texts" enable row level security;
create policy dispatch_row_security on "public"."pull_request_texts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."pull_request_texts" using (not (select public.dispatch_request_role()));

alter function public.issue_facts_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issue_filings_changed() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_bot_index_staging_prefixes() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issue_facts_changed(), public.issue_filings_changed(),
    public.merge_bot_index_staging_prefixes(),
    public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz)
from public, dispatch_app, dispatch_row_limited;
