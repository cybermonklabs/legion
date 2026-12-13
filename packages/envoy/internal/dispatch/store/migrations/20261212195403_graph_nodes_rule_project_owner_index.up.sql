-- pgmigrate:non-transactional
-- Splitting a legal compressed id can produce two incompressible parts. A hash index keeps
-- their equality lookup from imposing a second B-tree entry-size limit.
create index concurrently if not exists graph_nodes_rule_project_owner on public.graph_nodes
	using hash ((split_part(split_part(id, '#', 1), '/', 1) || '/' || split_part(split_part(id, '#', 1), '/', 2)))
	where kind in ('ask_block', 'comment_block', 'message_block');
