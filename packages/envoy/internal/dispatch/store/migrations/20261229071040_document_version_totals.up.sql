-- Parser totals belong to the rendering and effective schema that measured them.
-- Existing versions have no row; their index or owned load initializes the totals.
-- Earlier builds ignore this additive table during a rolling release or image rollback.
create table document_version_totals (
    artifact_id uuid not null references artifacts (id) on delete cascade,
    markdown_sha256 text not null,
    schema_digest text not null,
    -- squawk-ignore prefer-bigint-over-int
    schema_version integer not null,
    -- squawk-ignore prefer-bigint-over-int
    renderer_version integer not null,
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    totals jsonb not null,
    written_at timestamptz not null default now(),
    primary key (artifact_id, markdown_sha256, schema_digest, renderer_version)
);
grant select (artifact_id, markdown_sha256, schema_digest, schema_version, renderer_version, version, totals, written_at)
    on document_version_totals to dispatch_reader;
