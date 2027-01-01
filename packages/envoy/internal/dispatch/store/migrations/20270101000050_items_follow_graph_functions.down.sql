-- Run by hand, in one transaction, after the down file of 20270101000100, and only after every server is gone
-- that reads the two views.
drop view if exists public.ask_follows;
drop view if exists public.ask_answers;
drop function if exists public.graph_truncate_refused();
drop function if exists public.artifacts_item_guard();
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
drop function if exists public.item_addresses(text, text);
delete from public.schema_migrations where version = 20270101000050;
