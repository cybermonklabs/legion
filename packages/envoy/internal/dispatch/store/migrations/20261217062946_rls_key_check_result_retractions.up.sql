-- 20261217062946_rls_key_check_result_retractions.up.sql — check_result_retractions' keys:
-- project_key and target_project_key, its result's two issues' projects.
--
-- The key trigger check_result_retractions_keys sets both on each insert, and on an update of
-- result_id, from the issues the result names (check_results.issue_key and check_issue_key, through
-- dispatch_keys_from_check_result, 20261217062945), never from check_results' own new key columns,
-- so a retraction of a result the fill has not reached yet still gets its true keys. store.FillKeys
-- keys the rows stored before this migration. The foreign key (result_id, project_key,
-- target_project_key) to check_results names key columns this slice adds, so it lands in flip slice
-- 2, after its guard reads the fill done; no check lands here either.
--
-- Catalog changes alone: neither column has a default, so each add writes one pg_attribute row
-- under a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no
-- row. It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.check_result_retractions add column project_key text;
alter table public.check_result_retractions add column target_project_key text;
create trigger check_result_retractions_keys before insert or update of result_id on public.check_result_retractions
	for each row execute function public.dispatch_keys_from_check_result();
