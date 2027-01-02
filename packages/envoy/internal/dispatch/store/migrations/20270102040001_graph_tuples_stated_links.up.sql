-- 20270102040001_graph_tuples_stated_links.up.sql: the trigger on graph_tuples that keeps stated_links
-- (20270102040000).
--
-- An asserted row adds the link, and a row that ends the link takes it away where that row is the newer one. A link that
-- is stated again while it holds keeps its first row and time. The insert gives way to the link's own key alone, so an
-- address that another issue holds fails on stated_links_address and the whole write with it.
--
-- The condition names each link with both ends. The links of a document's save are of other kinds, so a save pays for
-- the condition and starts no function.
--
-- PostgreSQL runs the triggers of a table in the order of their names. While a table that the release before writes still
-- stands beside stated_links, the trigger that carries a row of graph_tuples into that table has a name that sorts before
-- stated_links_keep: a save of the release before holds its row of that table while it waits for stated_links, and the
-- other order would end one of two such saves as a deadlock.
--
-- Locks: SHARE ROW EXCLUSIVE on graph_tuples alone, for this short transaction. A try gives up after half a second, with
-- nothing applied, and the runner tries again. The function comes first, so that the table is not locked while it is made.
set local lock_timeout = '500ms';

create function public.stated_links_keep() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.asserted then
    insert into public.stated_links (from_kind, from_id, kind, to_kind, to_id, seq, at)
    values (new.from_kind, new.from_id, new.kind, new.to_kind, new.to_id, new.seq, new.at)
    on conflict (from_kind, from_id, kind, to_kind, to_id) do nothing;
  else
    delete from public.stated_links held
    where held.from_kind = new.from_kind and held.from_id = new.from_id and held.kind = new.kind
      and held.to_kind = new.to_kind and held.to_id = new.to_id and held.seq < new.seq;
  end if;
  return null;
end
$$;

revoke execute on function public.stated_links_keep() from public;

create trigger stated_links_keep
  after insert on public.graph_tuples
  for each row
  when (new.from_kind = 'issue'
    and (new.kind = 'needs' and new.to_kind = 'issue'
      or new.kind = 'affects' and new.to_kind = 'component'
      or new.kind = 'has_address' and new.to_kind = 'url'))
  execute function public.stated_links_keep();
