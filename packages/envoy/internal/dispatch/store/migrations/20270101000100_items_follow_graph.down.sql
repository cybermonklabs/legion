-- Run by hand, in one transaction, only after every server is gone that reads the two views or leaves the
-- author or the time of a new comment or question to the fill. The locks are taken together and never waited for.
lock table public.asks, public.comments, public.graph_nodes, public.graph_tuples
  in access exclusive mode nowait;
drop view if exists public.ask_follows;
drop view if exists public.ask_answers;
drop trigger if exists item_guard_truncate on public.graph_tuples;
drop trigger if exists item_guard_truncate on public.graph_nodes;
drop function if exists public.graph_truncate_refused();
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
drop function if exists public.graph_tuples_item_guard();
drop function if exists public.graph_nodes_item_guard();
drop function if exists public.item_guard(text, text);
drop function if exists public.asks_guard();
drop function if exists public.comments_guard();
drop function if exists public.ask_guard(uuid);
drop function if exists public.comment_guard(uuid);
drop function if exists public.item_copies_lock(text, uuid);
drop function if exists public.asks_fill();
drop function if exists public.comments_fill();
drop function if exists public.ask_copies(uuid);
drop function if exists public.comment_copies(uuid);
drop function if exists public.item_documents(text, text);
delete from public.schema_migrations where version = 20270101000100;
