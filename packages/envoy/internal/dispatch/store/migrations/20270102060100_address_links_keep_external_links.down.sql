-- Takes the trigger away that writes each has_address link into issue_external_links. The rows of both stay.
--
-- Run it with no build of the release that brought it, because that build writes the links alone.
set local lock_timeout = '500ms';
drop trigger address_links_keep_external_links on public.graph_tuples;
drop function public.address_links_keep_external_links();
delete from schema_migrations where version = 20270102060100;
