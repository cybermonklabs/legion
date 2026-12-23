-- A completed pass replaces a repository's loans. It may write a loan after an issue
-- it read has disappeared, or keep that loan until the next completed pass. Preserve that
-- behavior: no foreign key, no NOT NULL constraint, and no row deletion or policy change.
-- Derive each side separately. A missing lower or lender issue leaves just its side null.
-- The next migration serializes issue moves and deletes with replacements. The fill repairs
-- both pre-expansion rows and any keys that became stale before that migration ran.
alter table public.merge_window_stack_lending add column project_key text;
alter table public.merge_window_stack_lending add column target_project_key text;
create trigger merge_window_stack_lending_keys before insert or update of lower_issue, lender_issue on public.merge_window_stack_lending
	for each row execute function public.dispatch_keys_from_issue('lower_issue', 'lender_issue');
