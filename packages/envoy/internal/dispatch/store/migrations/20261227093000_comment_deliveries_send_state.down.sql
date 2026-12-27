do $$
begin
    set local lock_timeout = '500ms';
    alter table public.comment_deliveries
        drop column text_version,
        drop column text_version_set,
        drop column person_retry,
        drop column error_session_id,
        drop column shown_as_comment,
        drop column kept_sequence,
        drop column unknown_result,
        drop column retry_number;
    delete from public.schema_migrations where version = 20261227093000;
end $$;
