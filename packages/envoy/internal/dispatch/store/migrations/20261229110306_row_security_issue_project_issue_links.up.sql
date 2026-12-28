-- 20261229110306_row_security_issue_project_issue_links.up.sql
--
-- Adds the foreign key that holds the project that a row of issue_links copied to the project of its issue. NOT
-- VALID reads no stored row: the server validates the key once it runs. Writers of both tables wait until the
-- commit, and readers do not. This takes both locks at once and waits for neither: where a table is held, the
-- runner starts it again.
set local lock_timeout = '500ms';

lock table public.issues,
    public.issue_links
    in share row exclusive mode nowait;

alter table public."issue_links" add constraint "issue_links_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
