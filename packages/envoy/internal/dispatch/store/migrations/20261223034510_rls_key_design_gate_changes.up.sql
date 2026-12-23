-- The journal already has (issue) -> issues (key) ON DELETE CASCADE. Keep that relation
-- and append a nullable copy of the issue's project for later policy use. The old append
-- still names only issue, and the trigger also derives the project if that reference changes.
-- The composite foreign key copies a move into the journal without changing its entry.
-- It accepts pre-expansion rows with null project_key; the fill writes only that column.
--
-- Use the parent-first lock and short timeout of the other composite issue keys. The
-- migration changes the catalog only and leaves the existing admitting policies in place.
set local lock_timeout = '500ms';
lock table public.issues in share row exclusive mode;
alter table public.design_gate_changes add column project_key text;
create trigger design_gate_changes_keys before insert or update of issue on public.design_gate_changes
	for each row execute function public.dispatch_keys_from_issue('issue');
alter table public.design_gate_changes add constraint design_gate_changes_issue_project_fkey
	foreign key (issue, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
