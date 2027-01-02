-- How many items of each kind search_items holds and how many words their texts have together. The mean
-- length that an index of pg_textsearch ranks by also counts texts that are gone or changed, until a
-- join rewrites their segment, so it grows away from the rows. A job of the worker counts the rows
-- (store.CountSearchItemLengths), and the one keyword list takes its mean from here where
-- DISPATCH_SEARCH_KEYWORD_MEAN=live. No trigger keeps the counts, so no write of search_items waits.
create table public.search_item_lengths (
  kind text primary key,
  items bigint not null,
  words double precision not null,
  counted_at timestamptz not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kind, items, words, counted_at) on public.search_item_lengths to dispatch_reader;
  end if;
end
$$;
