-- 20261101182447_document_search.up.sql
-- replaces: 20261101182447_document_search.up.sql sha256:534f28766e534b767ca872828567973a4616a0496e30f407cc95a08e57378e17
-- replaces: 20261101182447_document_search.up.sql sha256:2e1fdfe5dbb7e9f13287d0bf8094bcf85bf91145a4c8fc45f7bf3bb079e5d948
-- replaces: 20261101182447_document_search.up.sql sha256:8fa604915a1c378399c69e9d34d79be5f9f8df050b781fce248374d04d5a8f59
-- replaces: 20261101182447_document_search.up.sql sha256:e7ea01d05918bc2caea2bee6db466d28fb6083a4c2e96dd1313b20c9b9075ea8
-- replaces: 20261101182447_document_search.up.sql sha256:6095fa01d7bbfcda784a65c29573c2b18b1b0614c14d149606a8f9f419cbaeda
-- One row for each document, holding the search vector of its latest version, with a GIN index
-- over that vector. Before it, search's document arm tested every document's latest version
-- through a lateral join over artifacts, because artifact_versions.search has no
-- index and can have none: 0010 left it out, since an index over every version would also find a
-- word that only an old version holds. artifact_versions measured 5.2 GiB when this migration
-- was written; a separate table indexes exactly the versions search reads.
--
-- Four columns, and no more. artifact_id is the key one row per document needs; number is what
-- the write guard of 20261101182454's trigger reads, so a late write of an older version never
-- replaces the latest; created_at is the other column the lateral supplied
-- (coalesce(i.updated_at, v.created_at) in the keyword arm, and the meaning candidate CTE read
-- nothing else from the version), so without it the lateral would have stayed; search is the
-- vector the index is on. A document's project, kind and issue come from a join to artifacts.
--
-- No foreign key to artifacts or artifact_versions: creating this table locks neither existing
-- table. When this migration was written, the pre-deploy census sized each table a `references`
-- points at, and a migration holding a create table was not exempt from its size limit, so a key
-- to artifact_versions, above that limit, would have refused every deploy carrying this
-- migration. Dispatch has no pre-deploy census now.
--
-- No trigger deletes a row of this table. Nothing is lost without a foreign key to artifacts:
-- every reader of this table joins artifacts on a.kind = 'doc', so a row whose document no longer
-- exists cannot surface. The artifact lifecycle implementation (api/artifact_removal.go)
-- describes what the delete route keeps or removes.
--
-- The table is `document_search (artifact_id, number, created_at, search)` and its GIN index is
-- `document_search_vector`. Before the release the related-item check and the related-terms probe
-- also tested each latest version from a lateral join, for example `v.search @@ q.tsq`.
--
-- Both statements lock only the new table, which other sessions cannot reach before commit; they
-- lock neither `artifacts` nor `artifact_versions`. The new table is empty and the migration
-- reads no other table, so its transaction takes milliseconds. No operator action is needed:
-- `20261101182454_artifact_versions_document_search_trigger` keeps the table in step and the fill
-- tracked by `20261101182501_document_search_backfill` covers stored documents, both in that boot.
create table document_search (
  artifact_id uuid primary key,
  number integer not null,
  created_at timestamptz not null,
  search tsvector not null
);
create index document_search_vector on document_search using gin (search);
