create table merge_bot_target_report_chunks (
    repo text not null,
    commit_sha text not null,
    staging uuid not null,
    push integer not null check (push > 0),
    digest text not null,
    chunk_index integer not null,
    chunk_count integer not null check (chunk_count between 1 and 32768),
    data bytea not null check (octet_length(data) between 1 and 32768),
    check (chunk_index >= 0 and chunk_index < chunk_count),
    primary key (repo, commit_sha, staging, push, digest, chunk_index)
);

-- The checked members and selectors let a resumed landing verify the same obligations.
alter table merge_bot_stagings add column landing_target_checks jsonb;
