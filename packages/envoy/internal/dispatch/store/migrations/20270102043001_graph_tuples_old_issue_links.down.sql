-- Only a server that writes the waits of an issue to graph_tuples needs the trigger, so none may serve when it goes.
set local lock_timeout = '500ms';

drop trigger if exists graph_link_old_issue_links on public.graph_tuples;
drop function if exists public.graph_link_old_issue_links();
