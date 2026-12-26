-- Source author restrictions mirror the existing graph author record so old and new writers agree in their transaction.
create function public.content_reader_person_sync() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare reader text;
begin
    reader := case when new.visibility = 'author' then
        coalesce(nullif(public.user_threads_login(new.made_by ->> 'owner'), ''),
            case when new.made_by ->> 'kind' = 'user' then public.user_threads_login(new.made_by ->> 'id') end, '') end;
    if new.kind = 'ask' then
        update public.asks set reader_person = reader where id::text = new.id and reader_person is distinct from reader;
    elsif new.kind = 'comment' then
        update public.comments set reader_person = reader where id::text = new.id and reader_person is distinct from reader;
    end if;
    return null;
end
$$;
revoke all on function public.content_reader_person_sync() from public;
create trigger content_reader_person_sync after insert or update of visibility, made_by on public.graph_nodes
    for each row when (new.kind in ('ask', 'comment')) execute function public.content_reader_person_sync();

-- Maintenance triggers reach their complete stored work even when the requesting writer cannot read an older projection.
alter function public.block_grammar_owe() security definer;
alter function public.block_grammar_owe() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.block_grammar_owe() from public;
alter function public.item_blocks_owe() security definer;
alter function public.item_blocks_owe() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.item_blocks_owe() from public;
alter function public.search_items_queue_by_id() security definer;
alter function public.search_items_queue_by_id() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.search_items_queue_by_id() from public;
alter function public.issues_search_items_queue() security definer;
alter function public.issues_search_items_queue() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.issues_search_items_queue() from public;
alter function public.messages_search_items_queue() security definer;
alter function public.messages_search_items_queue() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.messages_search_items_queue() from public;
alter function public.document_search_items_queue() security definer;
alter function public.document_search_items_queue() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.document_search_items_queue() from public;
alter function public.meaning_vectors_owner_changed() security definer;
alter function public.meaning_vectors_owner_changed() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.meaning_vectors_owner_changed() from public;
alter function public.search_coverage_count_embeddings() security definer;
alter function public.search_coverage_count_embeddings() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.search_coverage_count_embeddings() from public;
alter function public.search_coverage_count_rows() security definer;
alter function public.search_coverage_count_rows() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.search_coverage_count_rows() from public;
alter function public.search_coverage_artifact_versions_refresh() security definer;
alter function public.search_coverage_artifact_versions_refresh() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.search_coverage_artifact_versions_refresh() from public;
alter function public.search_coverage_artifacts_refresh() security definer;
alter function public.search_coverage_artifacts_refresh() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.search_coverage_artifacts_refresh() from public;
alter function public.search_coverage_issue_classes() security definer;
alter function public.search_coverage_issue_classes() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.search_coverage_issue_classes() from public;
alter function public.search_coverage_issues_refresh() security definer;
alter function public.search_coverage_issues_refresh() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.search_coverage_issues_refresh() from public;
alter function public.comments_watermark() security definer;
alter function public.comments_watermark() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comments_watermark() from public;
alter function public.comment_side_table_watermark() security definer;
alter function public.comment_side_table_watermark() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.comment_side_table_watermark() from public;
alter function public.events_session_title() security definer;
alter function public.events_session_title() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_session_title() from public;

-- Protection-only maintenance does not change a kept list's semantic watermark.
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
