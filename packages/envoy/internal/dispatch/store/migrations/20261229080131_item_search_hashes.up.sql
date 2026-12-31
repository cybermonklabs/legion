-- replaces: 20261229080131_item_search_hashes.up.sql sha256:d0d73144f3ae36b9cc9b9b5c8f66e05f397d77c86f574bb6100f5d1c2093e34b
-- A pull request can name an issue key or cite an address that is too long for an index entry, so an index over such words holds
-- their hashes, and a search compares hashes too.
-- `or replace`, because the index over this function can be built before the release that holds this file, and the function
-- with it. A database that ran the text without `or replace` holds the same function.
create or replace function public.item_search_hashes(p_entries text[]) returns bigint[]
language sql immutable strict parallel safe as $$ select array(select hashtextextended(entry, 0) from unnest(p_entries) entry) $$;
