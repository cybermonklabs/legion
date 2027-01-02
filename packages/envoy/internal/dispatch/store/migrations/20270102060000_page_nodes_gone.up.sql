-- 20270102060000_page_nodes_gone.up.sql: no node of the kind page is left, and neither is its type.
-- A page held the name of its role or session alone, and each of its three facts (part_of, state and
-- visibility) says what the role or the session says itself. The release before writes no page, so
-- nothing waits for these rows. No link ends at a page: if one does, this refuses and deletes nothing,
-- since the link would be lost with the page.
do $$
declare
  links bigint;
begin
  select (select count(*) from public.graph_tuples where to_kind = 'page')
       + (select count(*) from public.refs where to_kind = 'page')
       + (select count(*) from public.block_refs where to_kind = 'page')
       + (select count(*) from public.comment_block_refs where to_kind = 'page')
       + (select count(*) from public.ask_block_refs where to_kind = 'page')
       + (select count(*) from public.message_block_refs where to_kind = 'page')
    into links;
  if links > 0 then
    raise exception '% links end at a page of a role or a session: point each at the role or the session itself', links;
  end if;
end $$;
delete from public.graph_tuples where from_kind = 'page';
delete from public.graph_nodes where kind = 'page';
delete from public.graph_tuples where from_kind = 'supertag' and from_id = 'page';
delete from public.graph_nodes where kind = 'supertag' and id = 'page';
