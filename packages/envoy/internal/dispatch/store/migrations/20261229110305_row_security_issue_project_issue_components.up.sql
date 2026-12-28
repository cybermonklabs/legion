-- 20261229110305_row_security_issue_project_issue_components.up.sql
--
-- Adds the foreign key that holds the project that a row of issue_components copied to the project of its issue. NOT
-- VALID reads no stored row: the server validates the key once it runs. Writers of both tables wait until the
-- commit, and readers do not. This takes both locks at once and waits for neither: where a table is held, the
-- runner starts it again.
set local lock_timeout = '500ms';

lock table public.issues,
    public.issue_components
    in share row exclusive mode nowait;

alter table public."issue_components" add constraint "issue_components_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
