-- Drops the links that hold now. graph_tuples keeps each of them. Run it only once no process serves a build that reads
-- stated_links, and after the down file of 20270102040001, which drops the trigger that writes it.
-- Locks: ACCESS EXCLUSIVE on stated_links. Deleting the two records takes ROW EXCLUSIVE on key_fills and schema_migrations.
drop table public.stated_links;
drop function public.stated_links_row_security_stamp();
delete from public.key_fills where table_name = 'stated_links';
delete from public.schema_migrations where version = 20270102040000;
