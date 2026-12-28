-- Keep each replayed version private until the document's latest index is published.
create table document_block_replay (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    -- Version numbers match artifact_versions.number.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    -- squawk-ignore prefer-bigint-over-int
    base_version integer not null,
    indexed boolean not null,
    blocks jsonb not null,
    change_ids text[] not null,
    texts text[] not null,
    spelling_ids text[] not null,
    spellings text[] not null,
    primary key (artifact_id, base_version, version)
);
