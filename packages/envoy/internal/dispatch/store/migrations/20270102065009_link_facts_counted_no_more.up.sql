-- 20270102065009_link_facts_counted_no_more.up.sql: a fact that repeats a link of a text marks no kept count.
--
-- The kept counts of a question (backlink_counts) take the links of texts from text_links, and a change there marks the
-- question. So the delete of the facts that repeat those links changes no count. Without this file each deleted fact that
-- points at a question would mark it, and the worker would count millions of questions again for nothing.
--
-- Every other fact marks as before. The file replaces a function alone, so it locks no table.
create or replace function public.backlink_mark_graph_tuples() returns trigger
language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    if old.kind = 'attribute_of' and old.to_kind = 'supertag' then
      perform public.backlink_mark_pending('everything', array['']);
    end if;
    if old.to_kind in ('ask', 'ask_block') and old.kind not in ('in_document', 'part_of', 'replies_to')
      and not public.repeats_text_link(old.from_kind, old.from_id, old.kind, old.to_kind) then
      perform public.backlink_mark_links(array[old.to_kind], array[old.to_id]);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.kind = 'attribute_of' and new.to_kind = 'supertag' then
      perform public.backlink_mark_pending('everything', array['']);
    end if;
    if new.to_kind in ('ask', 'ask_block') and new.kind not in ('in_document', 'part_of', 'replies_to')
      and not public.repeats_text_link(new.from_kind, new.from_id, new.kind, new.to_kind) then
      perform public.backlink_mark_links(array[new.to_kind], array[new.to_id]);
    end if;
  end if;
  return null;
end $$;
