-- 20270102080000_text_links_held.up.sql — what a save reads before it writes the links of a text.
--
-- From this release on a save writes the links of a text into text_links itself. It plans what to write from what
-- the text holds, so the rows have to be right when it reads them. A server of the release before can have left
-- the text open (table_copy_open), because it saved a large text in the roll. text_links_held then makes its rows
-- right first. The caller holds the lock of the text.
--
-- The rows come from a statement of their own, because the statement that calls the function does not see what
-- the function wrote. of_kinds asks for the links of some kinds alone, none of them mentions: a save of a large
-- document that leaves its index to a later pass reads no more than those.
--
-- A rollback is an image rollback: the release before does not call the function.
create function public.text_links_held(of_kind text, of_id uuid, of_kinds text[] default null) returns setof public.text_links
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if exists (select from public.table_copy_open o
             where o.copy = 'text_links' and o.kind = of_kind and o.id = of_id::text and o.why <> 'differs') then
    while public.text_links_follow(of_kind, of_id, true) loop
      null;
    end loop;
  end if;
  if of_kinds is null then
    return query select l.* from public.text_links l where l.from_kind = of_kind and l.from_id = of_id;
  else
    return query select l.* from public.text_links l
      where l.from_kind = of_kind and l.from_id = of_id and l.kind <> 'mentions' and l.kind = any(of_kinds);
  end if;
end;
$$;

revoke execute on function public.text_links_held(text, uuid, text[]) from public;
