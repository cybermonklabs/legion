-- 20270102060000_page_nodes_gone.up.sql: no node of the kind page is left, and neither is its type.
-- A page held the name of its role or session alone, and each of its three facts (part_of, state and
-- visibility) says what the role or the session says itself. The release before writes no page, so
-- nothing waits for these rows.
delete from public.graph_tuples where from_kind = 'page';
delete from public.graph_nodes where kind = 'page';
delete from public.graph_tuples where from_kind = 'supertag' and from_id = 'page';
delete from public.graph_nodes where kind = 'supertag' and id = 'page';
