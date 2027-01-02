-- Takes the trigger away that makes each row of issue_external_links a link of the graph. The links stay.
--
-- Run it with no build that writes issue_external_links, and after the down files of the later versions.
set local lock_timeout = '500ms';
drop trigger issue_external_links_state_address on public.issue_external_links;
drop function public.issue_external_links_state_address();
delete from schema_migrations where version = 20270102060000;
