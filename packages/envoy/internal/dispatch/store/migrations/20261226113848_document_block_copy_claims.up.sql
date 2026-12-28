create table document_block_copy_claims (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    block_id text not null,
    -- Version numbers match artifact_versions.number.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    ask_id uuid not null,
    block_type text not null,
    block_sum text not null,
    ask_wording text not null,
    at timestamptz not null,
    who jsonb not null,
    source_event bigint not null,
    primary key (artifact_id, block_id)
);
