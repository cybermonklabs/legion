<<<<<<< 05a4f6ee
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

||||||| d853902591c6066fe414bd7f2036c97f2a665487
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
create trigger content_reader_person_sync_insert after insert on public.graph_nodes
    for each row when (new.kind in ('ask', 'comment') and new.visibility = 'author') execute function public.content_reader_person_sync();
create trigger content_reader_person_sync_update after update of visibility, made_by on public.graph_nodes
    for each row when (new.kind in ('ask', 'comment') and (old.visibility = 'author' or new.visibility = 'author')) execute function public.content_reader_person_sync();

=======
>>>>>>> origin/legion/i19-e812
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
-- It raises a list's mark for whoever calls it, so only the two owner-run triggers above may.
revoke all on function public.comment_list_mark(text, uuid, uuid) from public;
alter function public.events_session_title() security definer;
alter function public.events_session_title() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_session_title() from public;
