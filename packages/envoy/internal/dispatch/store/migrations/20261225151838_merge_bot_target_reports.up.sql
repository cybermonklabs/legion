create table merge_bot_target_report_chunks (
    repo text not null,
    commit_sha text not null,
    staging uuid not null,
    -- Report intake parses the push ordinal as a positive signed 32-bit integer.
    -- squawk-ignore prefer-bigint-over-int
    push integer not null check (push > 0),
    digest text not null,
    -- The table requires chunk_index < chunk_count, which is at most 32768.
    -- squawk-ignore prefer-bigint-over-int
    chunk_index integer not null,
    -- Report intake and the table both cap chunk_count at 32768.
    -- squawk-ignore prefer-bigint-over-int
    chunk_count integer not null check (chunk_count between 1 and 32768),
    data bytea not null check (octet_length(data) between 1 and 32768),
    check (chunk_index >= 0 and chunk_index < chunk_count),
    primary key (repo, commit_sha, staging, push, digest, chunk_index)
);

grant select (repo, commit_sha, staging, push, digest, chunk_index, chunk_count, data)
    on public.merge_bot_target_report_chunks to dispatch_reader;

-- The checked members and selectors let a resumed landing verify the same obligations.
alter table merge_bot_stagings add column landing_target_checks jsonb;
grant select (landing_target_checks) on public.merge_bot_stagings to dispatch_reader;
