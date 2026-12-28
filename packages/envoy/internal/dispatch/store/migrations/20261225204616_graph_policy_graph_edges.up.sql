-- Graph row policies restrict graph_edges without locking another existing table.
set local lock_timeout = '3s';
alter view "public"."graph_edges" set (security_invoker = true);
