-- 20261217063005_rls_key_search_text_versions_spec.up.sql — search_text_versions_spec's key:
-- project_key, its issue's project.
--
-- A row marks one issue version the keyword fill examined, and id is that issue's key. The key
-- trigger search_text_versions_spec_keys sets project_key on each insert, and on an update of id,
-- from the issue id names (dispatch_keys_from_issue, 20261217062945), so every row written from this
-- migration on, by this release or the one before, is keyed by its own insert; store.FillKeys keys
-- the rows stored before it. The trigger alone holds it: main gives the table no foreign key to
-- issues, so a row may outlive its issue, and a key that names no issue stays null.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.search_text_versions_spec add column project_key text;
create trigger search_text_versions_spec_keys before insert or update of id on public.search_text_versions_spec
	for each row execute function public.dispatch_keys_from_issue_unlocked('id');
