-- 20261229110304_row_security_issue_project_messages.up.sql
--
-- Adds the foreign key that holds the project that a row of messages copied to the project of its issue. NOT
-- VALID reads no stored row: the server validates the key once it runs. Writers of both tables wait until the
-- commit, and readers do not. The tables are locked first, in the order in which one write takes them.
set local lock_timeout = '500ms';

lock table public.issues,
    public.messages in share row exclusive mode;

alter table public."messages" add constraint "messages_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") not valid;
