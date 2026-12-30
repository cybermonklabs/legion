-- Run by hand, once no server that calls these functions runs any more: its reads of issues and projects would fail.
-- 20261230184821 replaces one of these functions, so its record goes too: the next upgrade then applies both.
drop function public.dispatch_issue_rank_revisions(text[]);
drop function public.dispatch_project_rank_revision(text);
drop function public.dispatch_issue_rank_revision(text);
drop function public.dispatch_read_issue_rank_revisions(text[]);
drop function public.dispatch_read_project_rank_revision(text);
drop function public.dispatch_read_issue_rank_revision(text);
delete from schema_migrations where version in (20261228185300, 20261230184821);
