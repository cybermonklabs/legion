-- 20261217063004_rls_key_search_coverage_issues.up.sql — search_coverage_issues' key: project_key,
-- its issue's project.
--
-- The key trigger search_coverage_issues_keys sets it on each insert and on every update, from the
-- issue key names (dispatch_keys_from_issue, 20261217062945), so every row written from this
-- migration on, by this release or the one before, is keyed by its own write; store.FillKeys keys
-- the rows stored before it. The trigger alone holds it: main gives the table no foreign key to
-- issues, so a row may outlive its issue, and a key that names no issue stays null. The table's
-- trigger search_coverage_issue_classes returns at once where has_text, model, matched and dead are
-- as they were (20261124011834), so the fill's update of the key alone writes no delta.
--
-- It fires on every update, not on an update of key alone, because an issue's move must not wait
-- on an embedding write: an embedding write holds its issue's row here (`for update`, in
-- search_coverage_issue_refresh) until it commits, and main holds an issue move to never wait on
-- one (store.TestMeaningVectorProjectMoveRepairsConcurrentCopy). So issues_rekey_children
-- (20261217063010) re-keys this table with `skip locked`, and a row it skipped takes its issue's
-- new project at that issue's next refresh, which this trigger re-derives the key on; the
-- coverage recount's periodic find of stale rows (embedqueue's staleIssueKeys) refreshes a row
-- whose key is not its issue's. No restricted request reads this table: its only readers are
-- embedqueue's counts and coverage loops, and the coverage route answers 404 to any caller who may
-- not read every project before it reads a count (api/search_coverage.go:36-58).
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.search_coverage_issues add column project_key text;
create trigger search_coverage_issues_keys before insert or update on public.search_coverage_issues
	for each row execute function public.dispatch_keys_from_issue('key');
