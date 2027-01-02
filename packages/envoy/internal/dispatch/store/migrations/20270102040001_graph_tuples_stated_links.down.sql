-- Stops keeping stated_links, whose rows then no longer follow graph_tuples. Run it only once no process serves a build
-- that reads stated_links, and then the down file of 20270102040000.
-- Locks: ACCESS EXCLUSIVE on graph_tuples while the trigger is dropped.
drop trigger stated_links_keep on public.graph_tuples;
drop function public.stated_links_keep();
delete from public.schema_migrations where version = 20270102040001;
