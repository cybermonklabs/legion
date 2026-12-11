-- 20261101182447_document_search.up.sql
-- replaces: 20261101182447_document_search.up.sql sha256:534f28766e534b767ca872828567973a4616a0496e30f407cc95a08e57378e17
-- replaces: 20261101182447_document_search.up.sql sha256:2e1fdfe5dbb7e9f13287d0bf8094bcf85bf91145a4c8fc45f7bf3bb079e5d948
-- One row for each document, holding the search vector of its latest version, with a GIN index
-- over that vector. Search's document arm tests every document's latest version through a lateral
-- join over artifacts (api/search.go searchKeywordLegs), because artifact_versions.search has no
-- index and can have none: 0010 left it out, since an index over every version would also find a
-- word that only an old version holds. artifact_versions measured 5.2 GiB when this migration
-- was written; a separate table indexes exactly the versions search reads.
--
-- Four columns, and no more. artifact_id is the key one row per document needs; number is what
-- the write guard of 20261101182454's trigger reads, so a late write of an older version never
-- replaces the latest; created_at is the other column the lateral supplies today
-- (coalesce(i.updated_at, v.created_at) in the keyword arm, and the meaning candidate CTE reads
-- nothing else from the version), so without it the lateral would stay; search is the vector the
-- index is on. A document's project, kind and issue come from a join to artifacts, as they do
-- today.
--
-- No foreign key to artifacts or artifact_versions: creating this table locks neither existing
-- table. When written, a foreign key would also have subjected the referenced table to the
-- then-current migration-size policy.
--
-- No delete path, and no trigger for one. Every reader of this table joins artifacts on
-- a.kind = 'doc', so a row for a document that no longer exists cannot surface, and no production
-- code path deletes an artifact or an artifact_version - the only deletes of either in the tree
-- are in tests. A failure nobody has seen earns no protection here, so the release that first
-- deletes a document is the release that adds the delete path.
--
-- The table is `document_search (artifact_id, number, created_at, search)` and its GIN index is
-- `document_search_vector`. Before the release the related-item check and the related-terms probe
-- also tested each latest version from a lateral join, for example `v.search @@ q.tsq`. The current
-- readers are `searchDocumentKeywordLeg` in `api/search.go`, `api/related_statements.go` and
-- `api/related_terms.go`.
--
-- When written, the migration preflight did not exempt CREATE TABLE; this explains the
-- historical separation, not a current admission rule.
--
-- Both statements lock only the new table, which other sessions cannot reach before commit; they
-- lock neither `artifacts` nor `artifact_versions`. The new table is empty and the migration
-- reads no other table. No operator action is needed:
-- `20261101182454_artifact_versions_document_search_trigger` keeps the table in step and the fill
-- tracked by `20261101182501_document_search_backfill` covers stored documents, both in that boot.
create table document_search (
  artifact_id uuid primary key,
  number integer not null,
  created_at timestamptz not null,
  search tsvector not null
);
create index document_search_vector on document_search using gin (search);
