-- Run by hand, in one transaction, only after every server is gone that leaves the author or the time of a new
-- comment or question to the fill. The locks are taken together and never waited for.
lock table public.artifacts, public.asks, public.comments, public.graph_nodes, public.graph_tuples
  in access exclusive mode nowait;
drop trigger if exists item_guard_truncate on public.graph_tuples;
drop trigger if exists item_guard_truncate on public.graph_nodes;
drop trigger if exists item_guard_delete on public.artifacts;
drop trigger if exists item_guard_update on public.artifacts;
drop trigger if exists item_guard_delete on public.graph_tuples;
drop trigger if exists item_guard_update on public.graph_tuples;
drop trigger if exists item_guard_insert on public.graph_tuples;
drop trigger if exists item_guard_delete on public.graph_nodes;
drop trigger if exists item_guard_update on public.graph_nodes;
drop trigger if exists item_guard_update on public.asks;
drop trigger if exists item_guard_insert on public.asks;
drop trigger if exists item_fill on public.asks;
drop trigger if exists item_guard_update on public.comments;
drop trigger if exists item_guard_insert on public.comments;
drop trigger if exists item_fill on public.comments;
delete from public.schema_migrations where version = 20270101000100;
