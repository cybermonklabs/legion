-- The block listing of a document version that the block-index reconciliation has not indexed
-- yet: each block's id, type, byte range in the version's markdown and written attributes, and in
-- a write's listing the sum of its text.
-- Stored Markdown carries no id of an untyped block, so without the listing the reconciliation
-- could index only the latest version, from the live document. A write that leaves its version
-- owed records the listing of the tree it rendered (carried false), and the reconciliation indexes
-- each recorded version in order. For a version with no listing, written by a build before this
-- table, the reconciliation records where it carried the index's rows through that version
-- (carried true): only the rows whose blocks read the same there, each at its place. Each row is
-- deleted once the block index holds its version. A build that predates the table neither writes
-- nor reads it.
create table document_version_listings (
  artifact_id uuid not null references artifacts(id) on delete cascade,
  -- A version is an artifact_versions number, an integer column, as in document_indexed_versions.
  -- squawk-ignore prefer-bigint-over-int
  version integer not null,
  carried boolean not null,
  blocks jsonb not null,
  primary key (artifact_id, version)
);

-- The latest version the reconciliation carried a document's rows through, which the owed read
-- of a block reads on every read (refs.KeepUnchangedVersion), found without walking the written
-- listings above it.
create index document_version_listings_carried on document_version_listings (artifact_id, version) where carried;
