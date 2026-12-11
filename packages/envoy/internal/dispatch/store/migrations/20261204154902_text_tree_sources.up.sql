-- The display tree's source ranges are keyed by the same text sum, mode and parser
-- version as text_trees. Only document text has source rows. The hourly retention
-- deletes old versions from both tables, using this index to find the source rows.
-- mode and version keep text_trees' own types (smallint, integer), so the two tables share one key.
-- The previous build neither reads nor writes these new tables. Rolling back the image
-- leaves them unused and needs no schema rollback.
create table text_tree_sources (
    sum bytea not null,
    -- squawk-ignore prefer-bigint-over-smallint
    mode smallint not null,
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    sources bytea not null,
    created_at timestamptz not null default now(),
    primary key (sum, mode, version)
);

create index text_tree_sources_version on text_tree_sources (version);

-- Each document keeps one live source record, for its newest recorded version.
-- Deleting that version also deletes its record.
-- number keeps the type of artifact_versions.number (integer), which its foreign key references.
create table artifact_version_sources (
    artifact_id uuid primary key,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    sources bytea not null,
    created_at timestamptz not null default now(),
    foreign key (artifact_id, number) references artifact_versions (artifact_id, number) on delete cascade
);
