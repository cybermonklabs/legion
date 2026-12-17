-- 20261217063004_rls_key_search_coverage_issues.up.sql — search_coverage_issues' key: project_key,
-- its issue's project.
--
-- The key trigger search_coverage_issues_keys sets it on each insert, and on an update of key, from
-- the issue key names (dispatch_keys_from_issue, 20261217062945), so every row written from this
-- migration on, by this release or the one before, is keyed by its own insert; store.FillKeys keys
-- the rows stored before it. The trigger alone holds it: main gives the table no foreign key to
-- issues, so a row may outlive its issue, and a key that names no issue stays null. The table's
-- trigger search_coverage_issue_classes returns at once where has_text, model, matched and dead are
-- as they were (20261124011834), so the fill's update of the key alone writes no delta.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.search_coverage_issues add column project_key text;
create trigger search_coverage_issues_keys before insert or update of key on public.search_coverage_issues
	for each row execute function public.dispatch_keys_from_issue('key');
