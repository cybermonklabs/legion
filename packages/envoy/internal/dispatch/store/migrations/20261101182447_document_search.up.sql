-- 20261101182447_document_search.up.sql
-- replaces: 20261101182447_document_search.up.sql sha256:534f28766e534b767ca872828567973a4616a0496e30f407cc95a08e57378e17
-- One row for each document, holding the search vector of its latest version with markdown,
-- with a GIN index over that vector. Before this release search tested each document's latest
-- version through a lateral join over artifact_versions because artifact_versions.search has no
-- index: 0010 left it out, since an index over every version would also find a
-- word that only an old version holds, and artifact_versions measured 5.2 GiB, above the size the
-- ordinary pre-deploy limit admitted. A table holding the versions current keyword search reads is
-- an index over them that the census allows.
--
-- Four columns, and no more. artifact_id is the key one row per document needs; number is what
-- the write guard of 20261101182454's trigger reads, so a late write of an older version never
-- replaces the latest; created_at is the other column the old lateral supplied
-- (coalesce(i.updated_at, v.created_at) in the keyword arm, and the meaning candidate CTE reads
-- nothing else from the version), so without it that version lookup would stay; search is the
-- vector
-- index is on. A document's project, kind and issue come from a join to artifacts, as they do
-- today.
--
-- No foreign key, to artifacts or to artifact_versions: a `references` makes the pre-deploy
-- census size the table it points at (internal/pgmigrate/touched.go). When this shipped,
-- a key to artifact_versions would have refused deploys over that table above the census limit.
--
-- No delete path in the shipping release, and no trigger for one. Document readers join artifacts
-- on
-- a.kind = 'doc', so a row for a document that no longer exists cannot surface. At release time no
-- production code path deleted an artifact or a version; only tests did.
-- The document removal path now explicitly deletes versions and the search row
-- before deleting the artifact (api/artifact_removal.go artifactRemovalClears).
--
-- The table is `document_search (artifact_id, number, created_at, search)` and its GIN index is
-- `document_search_vector`. Before the release the related-item check and the related-terms probe
-- also tested each latest version from a lateral join, for example `v.search @@ q.tsq`. The current
-- readers are `searchDocumentKeywordLeg` in `api/search.go`, `api/related_statements.go` and
-- `api/related_terms.go`.
--
-- The pre-deploy census, `pgmigrate.Census` (`envoy-dispatch census`), did not exempt `create
-- table` at the time. It now classifies a new table and its indexes as catalog-only; it still sizes
-- a table named in `references` and applies the size limit if the migration as a whole does not
-- qualify for an exemption.
--
-- Both statements lock only the new table, which other sessions cannot reach before commit; they
-- lock neither `artifacts` nor `artifact_versions` and take milliseconds. The census answers `0`:
-- the new table is empty and the migration reads no other table. No operator action is needed:
-- `20261101182454_artifact_versions_document_search_trigger` keeps the table in step and the fill
-- tracked by `20261101182501_document_search_backfill` covers stored documents, both in that boot.
create table document_search (
  artifact_id uuid primary key,
  number integer not null,
  created_at timestamptz not null,
  search tsvector not null
);
create index document_search_vector on document_search using gin (search);
