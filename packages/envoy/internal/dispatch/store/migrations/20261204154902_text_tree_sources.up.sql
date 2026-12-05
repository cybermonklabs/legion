-- The display tree's source ranges are keyed by the same text sum, mode and parser
-- version as text_trees. Only document text has source rows. The hourly retention
-- deletes old versions from both tables, using this index to find the source rows.
create table text_tree_sources (
    sum bytea not null,
    mode smallint not null,
    version integer not null,
    sources bytea not null,
    created_at timestamptz not null default now(),
    primary key (sum, mode, version)
);

create index text_tree_sources_version on text_tree_sources (version);

-- Each document keeps one live source record, for its newest recorded version.
-- Deleting that version also deletes its record.
create table artifact_version_sources (
    artifact_id uuid primary key,
    number integer not null,
    sources bytea not null,
    created_at timestamptz not null default now(),
    foreign key (artifact_id, number) references artifact_versions (artifact_id, number) on delete cascade
);
