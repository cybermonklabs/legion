-- 20261217062954_rls_key_issue_component_members.up.sql — the foreign key that holds
-- issue_component_members' project_key to its issue's.
--
-- issue_component_members already stores project_key, which its one writer sets to the issue's
-- project (api/issue_components.go, writeIssueComponents), so the table takes no new column and no
-- trigger. The foreign key (issue_key, project_key) to issues (key, project_key), added not valid and
-- cascading a delete as the table's own foreign key through issue_components does, holds every later
-- insert and update to its issue's key; flip slice 2 validates it, which reads every stored row.
--
-- A catalog change alone: the not valid foreign key takes SHARE ROW EXCLUSIVE on this table and on
-- issues and reads no row. It rewrites and refuses no row, and the release before writes the issue's
-- own project, which the key admits. Rollback is an image rollback, and the key stays.
alter table public.issue_component_members add constraint issue_component_members_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
