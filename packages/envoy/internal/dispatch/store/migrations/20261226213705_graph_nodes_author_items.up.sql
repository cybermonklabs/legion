-- pgmigrate:non-transactional
-- The comments and asks whose node reserves them for their author. Each search coverage report first
-- asks whether there is one, and in the usual case the index answers that from no row.
create index concurrently if not exists graph_nodes_author_items
    on public.graph_nodes (kind, id) where visibility = 'author' and kind in ('ask', 'comment');
