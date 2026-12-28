-- A deferred version keeps the block IDs and positions its writer read. An older writer cannot
-- provide them, so reconciliation records only the indexed rows it can carry through that version.
-- Earlier releases neither read nor write this table. Rolling back can leave it in place.
create table document_version_listings (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    -- The version is an artifact_versions number.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    carried boolean not null,
    blocks jsonb not null,
    markdown_sha256 text,
    -- The declared schema version at the time the writer read the Markdown.
    -- squawk-ignore prefer-bigint-over-int
    schema_version integer,
    primary key (artifact_id, version)
);

-- A spelling can change without moving the block's last meaningful change. Keep that version's
-- bytes for current references and historical pins, separate from the change records.
create table document_block_spellings (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    block_id text not null,
    -- The version is an artifact_versions number.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    text text not null,
    primary key (artifact_id, block_id, version)
);
