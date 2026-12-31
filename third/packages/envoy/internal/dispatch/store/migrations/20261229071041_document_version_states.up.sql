-- One latest recorded state per document bounds retained state vectors and delete sets.
-- A reader requires the latest version, its text checksum, schema and renderer to match.
-- Versions written by earlier builds have no state and keep the whole initialization path.
-- Earlier builds ignore this additive table during a rolling release or image rollback.
create table document_version_states (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    markdown_sha256 text not null,
    schema_digest text not null,
    -- squawk-ignore prefer-bigint-over-int
    renderer_version integer not null,
    state_vector bytea not null,
    delete_set bytea not null,
    block_ends bytea not null,
    spread_blocks bytea not null,
    transformed_blocks bytea not null,
    -- squawk-ignore prefer-bigint-over-smallint
    render_flags smallint not null,
    written_at timestamptz not null default now()
);
grant select (artifact_id, version, markdown_sha256, schema_digest, renderer_version, state_vector, delete_set,
    block_ends, spread_blocks, transformed_blocks, render_flags, written_at)
    on document_version_states to dispatch_reader;
