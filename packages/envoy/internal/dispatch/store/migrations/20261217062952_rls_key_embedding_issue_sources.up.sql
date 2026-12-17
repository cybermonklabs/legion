-- 20261217062952_rls_key_embedding_issue_sources.up.sql — embedding_issue_sources' key:
-- project_key, its issue's project.
--
-- The key trigger embedding_issue_sources_keys sets it on each insert, and on an update of key,
-- from the issue key names (dispatch_keys_from_issue, 20261217062945), so every row written from
-- this migration on, by this release or the one before, is keyed by its own insert; store.FillKeys
-- keys the rows stored before it. The trigger alone holds it: main gives the table no foreign key
-- to issues, so a row may outlive its issue, and a key that names no issue stays null.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.embedding_issue_sources add column project_key text;
create trigger embedding_issue_sources_keys before insert or update of key on public.embedding_issue_sources
	for each row execute function public.dispatch_keys_from_issue_unlocked('key');
