-- 20261214085220_capture_retention_copies.up.sql
--
-- The copies of the history a Markdown version still needs, kept until that version is captured
-- or classified. A version stores its Markdown and a cursor into its document's history
-- (artifact_versions.doc_update_version), not the tree it was rendered from, so the history rows
-- at or below that cursor, and the document's snapshots, are the only evidence a later recovery
-- can rebuild the version's tree from. Compaction rewrites and deletes those rows, and a prune, a
-- rebuild, a snapshot overwrite and a document's history delete remove them, in this build and in
-- the build before it. A keyed upload's request_keys row names the version the upload wrote in its
-- recovery point ({artifact_id, version}), which binds the upload to that version, and both expiry
-- deletes of request_keys remove it after a day.
--
-- A version still needs history while it holds Markdown and has neither a source row
-- (artifact_version_sources) nor a classification row (version_source_classifications). The
-- triggers of the migrations after this one copy each row such a version needs into these tables
-- before an UPDATE or a DELETE removes it: a doc_updates row at or below the version's cursor
-- (every row, where the cursor is 0), any doc_snapshots row of its document, and a committed
-- request_keys row whose recovery point names the version. store.RetireCaptureRetention removes a
-- document's copies once no version of it needs them, or once its document's rows are gone.
--
-- Each table is keyed by its own identity, never by the key of the row it copies: a doc_updates
-- version number a prune freed is taken again by the next append, a snapshot name is overwritten,
-- and a request key past its window is claimed again under the same primary key, and each of those
-- rows is copied as a row of its own, beside the earlier copy, which nothing overwrites.
--
--   capture_retention_doc_updates     a doc_updates row whole: its document, version, bytes,
--                                     content_changed class and created_at.
--   capture_retention_doc_snapshots   a doc_snapshots row whole: its document, name, version,
--                                     state and created_at.
--   capture_retention_request_keys    a committed upload's request_keys row: the document and
--                                     version its recovery point names, the point itself, the key,
--                                     the request's digest and route (method, path), the attempt,
--                                     committed_at and created_at, and the answer where one was
--                                     stored (status, headers, response). No writer transaction is
--                                     recorded, since request_keys holds none.
--
-- copied_at is the copying transaction's now(), which orders a copy against the versions written
-- before and after the row was removed.
--
-- No foreign key reaches artifacts or artifact_versions: a copy stays until the retirement removes
-- it, and a key would lock artifacts in this migration and on each copy. The keyed-request layer
-- never reads request_keys copies, so a copy extends no key's replay window.
--
-- New tables: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes them.
create table capture_retention_doc_updates (
  id bigint generated always as identity primary key,
  artifact_id uuid not null,
  version bigint not null,
  update bytea not null,
  content_changed boolean not null,
  created_at timestamptz not null,
  copied_at timestamptz not null default now()
);

create index capture_retention_doc_updates_artifact on capture_retention_doc_updates (artifact_id);

create table capture_retention_doc_snapshots (
  id bigint generated always as identity primary key,
  artifact_id uuid not null,
  name text not null,
  version bigint not null,
  state bytea not null,
  created_at timestamptz not null,
  copied_at timestamptz not null default now()
);

create index capture_retention_doc_snapshots_artifact on capture_retention_doc_snapshots (artifact_id);

create table capture_retention_request_keys (
  id bigint generated always as identity primary key,
  artifact_id uuid not null,
  -- The version number recovery names is an artifact_versions.number, an integer.
  -- squawk-ignore prefer-bigint-over-int
  version_number integer not null,
  recovery jsonb not null,
  login text not null,
  idempotency_key text not null,
  request_digest text not null,
  method text not null,
  path text not null,
  -- request_keys.attempt is an integer, and a copy keeps the column's type.
  -- squawk-ignore prefer-bigint-over-int
  attempt integer not null,
  committed_at timestamptz not null,
  created_at timestamptz not null,
  -- request_keys.status is an integer, and a copy keeps the column's type.
  -- squawk-ignore prefer-bigint-over-int
  status integer,
  headers jsonb,
  response bytea,
  copied_at timestamptz not null default now()
);

create index capture_retention_request_keys_version on capture_retention_request_keys (artifact_id, version_number);
