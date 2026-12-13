-- 20261203203220_artifact_versions_text_form.up.sql — the stored form of each document version, in
-- a table of its own keyed by the version row.
--
-- A document version stores either its whole text in artifact_versions.markdown or a reverse byte
-- delta applied to the version numbered one above it, together with the UTF-8 byte length and the
-- SHA-256 of the version's text, so a corrupt chain is refused rather than read as other text. A
-- version also records the schema version that reads its document. artifact_version_forms holds
-- those facts, one row a version, keyed by artifact_versions.id. A version row whose markdown is
-- not null reads its markdown, whatever its form row holds; one whose markdown is null and whose
-- form row holds text_form 2 is a delta row; one whose markdown is null with no form row, or with
-- a form row whose text_form is null, is a file version. A version row with no form row was written
-- before this migration or by the previous release: it records no schema version and is admitted
-- by parsing.
--
-- Each insert of a document version writes its form row in the statement that inserts the version
-- row (versions.Insert). A table of its own, rather than columns of artifact_versions, because an
-- alter table of artifact_versions takes ACCESS EXCLUSIVE on it, which waits behind every reader
-- of the previous release and holds back every read after it. There is no foreign key to
-- artifact_versions, since a foreign key takes SHARE ROW EXCLUSIVE on the table it references; the
-- statement that deletes a document's versions deletes their form rows with them
-- (versions.DeleteVersionsOf). The previous release never names this table.
--
-- The statement creates an empty table and takes no lock on any existing relation.
create table artifact_version_forms (
  version_id uuid primary key,  -- artifact_versions.id of the version row; no foreign key
  -- Each integer column below is bounded far below its type's limit, so none takes bigint:
  -- text_form is null or 2; delta_base is a version number, and artifact_versions.number is
  -- integer; text_length is a text value's byte length, which PostgreSQL bounds at 1 GB; and
  -- schema_version is a pmdoc schema version.
  -- squawk-ignore prefer-bigint-over-smallint
  text_form smallint,           -- null: the row's text is whole in artifact_versions.markdown; 2: a reverse byte delta
  -- squawk-ignore prefer-bigint-over-int
  delta_base integer,           -- the version number the delta applies to: the version row's number + 1
  delta jsonb,                  -- versions.Encode's JSON array of [offset, length] copies and string inserts
  text_sha256 bytea,            -- SHA-256 of the version's UTF-8 text (delta rows)
  -- squawk-ignore prefer-bigint-over-int
  text_length integer,          -- UTF-8 byte length of the version's text (delta rows)
  -- squawk-ignore prefer-bigint-over-int
  schema_version integer,       -- pmdoc.DocumentSince of the document the version holds; null where not recorded
  constraint artifact_version_forms_shape check (
    ((text_form is null and delta is null and delta_base is null and text_sha256 is null and text_length is null)
      or (text_form = 2 and delta is not null and delta_base is not null
          and octet_length(text_sha256) = 32 and text_length >= 0)) is true
    and (schema_version is null or schema_version >= 1) is true
  )
);
