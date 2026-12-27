-- pgmigrate:statement-timeout 1s
set local lock_timeout = '500ms';

alter table public.comment_deliveries
    add column text_version timestamptz,
    add column text_version_set boolean,
    add column person_retry boolean,
    add column error_session_id text,
    add column shown_as_comment boolean,
    add column kept_sequence bigint,
    add column unknown_result boolean,
    add column retry_number bigint;
