-- Run by hand, only while ask_followers stands: 20270102100300 drops it, and no file brings it back.
--
-- psql takes no first lock as the runner of the migrations does. So the first lock here waits longer than deadlock_timeout,
-- 1 s by default, because only then does PostgreSQL end a routine autovacuum. It stops no read and no save.
set local lock_timeout = '2s';
lock table public.graph_nodes, public.ask_followers in share update exclusive mode;
set local lock_timeout = '500ms';
lock table public.graph_nodes, public.ask_followers in share row exclusive mode nowait;
alter table public.ask_followers
  add constraint ask_followers_node foreign key (node_kind, node_address) references public.graph_nodes (kind, id) not valid;
delete from public.schema_migrations where version = 20270102100200;
