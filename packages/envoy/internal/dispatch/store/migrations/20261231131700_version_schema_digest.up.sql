-- schema_digest names the block schema under which a version's text and token were made
-- (pmdoc.Schema.Digest). A row of the release before names none and holds '', and so does a copied
-- version's: such a text is compared with the document before it is served. The default is a
-- constant, so no stored row is rewritten, and a server of the release before goes on writing its
-- rows.
lock table public.artifact_version_forms in access exclusive mode nowait;
alter table public.artifact_version_forms add column schema_digest text not null default '';
grant select (schema_digest) on public.artifact_version_forms to dispatch_reader;
