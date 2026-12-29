-- Run by hand, once no server that calls these functions runs any more: its reads of issues and projects would fail.
drop function public.dispatch_project_rank_revisions(text[]);
drop function public.dispatch_issue_rank_revisions(text[]);
drop function public.dispatch_project_rank_revision(text);
drop function public.dispatch_issue_rank_revision(text);
drop function public.dispatch_read_project_rank_revisions(text[]);
drop function public.dispatch_read_issue_rank_revisions(text[]);
drop function public.dispatch_read_project_rank_revision(text);
drop function public.dispatch_read_issue_rank_revision(text);
