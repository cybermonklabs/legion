-- 20270102004906_item_moved_to.up.sql — the item that an ask, a comment, a requirement or a check became.
--
-- An item's kind is part of its address, so a change of an item's kind makes a new item of the new
-- kind in the old one's place, takes the old one away, and writes one moved_to tuple from the old
-- item to the new one (graphstore.TupleMovedTo). A later change of the new item writes another
-- tuple from it, so a chain is the normal case. moved_to_reach(address) starts at a block address
-- and cannot start at an item.
--
-- item_moved_to(from_kind, from_id) is the reading that starts at an item. It follows the newest
-- moved_to that the item states now, read as the store reads a current tuple
-- (graphstore.CurrentTupleRead: the newest tuple of each far end by seq, kept while it asserts),
-- the newest of those by seq, then the newest out of the item that one names, and so on; an older
-- moved_to out of the same item is never followed. The graph census reads the same steps. It
-- answers the last item, as (kind, id), where at least one tuple was followed, at most 8
-- (graphstore.MovedToHops), and the store holds a node of that kind and id in any state: a deleted
-- comment, a retracted ask and a gone requirement or check keep their nodes. It answers nulls for
-- an item that states no moved_to, a last item no node holds, and a chain that still goes on after
-- the eighth tuple, which a cycle always does. It reads with its caller's rights.
--
-- Rolling deploy. One new function and nothing else: the release before this one names none, and
-- nothing it runs changes. Rolling back past this migration is an image rollback alone; the
-- function left behind is called by nothing that release runs.
create function public.item_moved_to(from_kind text, from_id text, out kind text, out id text)
  language plpgsql stable strict parallel safe
  as $$
declare
  reached_kind text := from_kind;
  reached text := from_id;
  next_kind text;
  next_id text;
begin
  for hop in 0 .. 8 loop
    select moved.to_kind, moved.to_id into next_kind, next_id
    from (
      select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.asserted, t.seq
      from graph_tuples t
      where t.from_kind = reached_kind and t.from_id = reached and t.kind = 'moved_to' and t.to_kind <> 'value'
      order by t.to_kind, t.to_id, t.seq desc
    ) moved
    where moved.asserted
    order by moved.seq desc
    limit 1;
    if not found then
      if hop > 0 and exists (select from graph_nodes n where n.kind = reached_kind and n.id = reached) then
        kind := reached_kind;
        id := reached;
      end if;
      return;
    end if;
    reached_kind := next_kind;
    reached := next_id;
  end loop;
end
$$;
