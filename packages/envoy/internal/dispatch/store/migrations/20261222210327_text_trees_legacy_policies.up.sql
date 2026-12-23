-- Install class W on the legacy child by itself. Retention may have already dropped it.
-- Name the optional relation in the DDL so the runner can take its first lock if it exists.
alter table if exists public.text_trees_legacy enable row level security;
select public.dispatch_secure_text_tree_relation('text_trees_legacy');
