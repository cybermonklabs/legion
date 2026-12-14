-- The block text sums of a document version that a build before document_version_listings stored,
-- which the owed read of a block reads (refs.KeepUnchangedVersion): one row for each block of the
-- version as this build's renderer cuts its stored markdown, the first block of each id, with the
-- sha256 of its text and whether a sibling reads the same as it, and one row with no block, which
-- says the version's sums are recorded, so a version with that row and no row of a block does not
-- hold that block. A read that parses such a version records its sums here, so every server
-- process and every later deploy reads them rather than parsing the version again, and the
-- block-index reconciliation records them for a retired document, which it does not index. A read
-- of one block reads that block's rows alone. A version's sums never change, since its stored
-- markdown does not. The reconciliation indexes nothing from these rows, and deletes each one once
-- the block index holds its version. A build that predates the table neither writes nor reads it.
create table document_version_sums (
  artifact_id uuid not null references artifacts(id) on delete cascade,
  -- A version is an artifact_versions number, an integer column, as in document_indexed_versions.
  -- squawk-ignore prefer-bigint-over-int
  version integer not null,
  block_id text,
  sum bytea,
  repeated boolean not null default false,
  check ((block_id is null) = (sum is null)),
  unique nulls not distinct (artifact_id, block_id, version)
);
