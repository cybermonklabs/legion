-- 20261203203220_artifact_versions_text_form.up.sql — delta storage columns and declared schema
-- version on artifact_versions (INFRA-7476).
--
-- A document version stores either its whole markdown (text_form is null, as every row at the
-- base) or a reverse byte delta applied to version number + 1 (text_form = 2), together with the
-- UTF-8 byte length and SHA-256 of the version's text so a corrupt chain is refused rather than
-- returning wrong bytes. schema_version records pmdoc.DocumentSince of the tree whose rendering
-- the row stores, null for file rows and rows written before this release.
--
-- All six columns are nullable with no default, and the row-shape constraint is NOT VALID, so
-- Postgres records them in the catalog alone and reads or rewrites no existing row. The release
-- before this one names its columns in every select and insert on artifact_versions and writes
-- whole rows only, which meet the constraint. The statement holds artifact_versions in ACCESS
-- EXCLUSIVE for the catalog write alone.
alter table artifact_versions
  add column text_form smallint,
  add column delta_base integer,
  add column delta jsonb,
  add column text_sha256 bytea,
  add column text_length integer,
  add column schema_version integer,
  add constraint artifact_versions_text_form check (
    ((text_form is null and delta is null and delta_base is null)
      or (text_form = 2 and markdown is null and content is null and delta is not null
          and delta_base = number + 1 and octet_length(text_sha256) = 32 and text_length >= 0)) is true
    and (schema_version is null or schema_version >= 1) is true
  ) not valid;
