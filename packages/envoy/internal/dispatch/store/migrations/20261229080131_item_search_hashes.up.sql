-- A pull request can name an issue key or cite an address that is too long for an index entry, so an index over such words holds
-- their hashes, and a search compares hashes too.
create function public.item_search_hashes(p_entries text[]) returns bigint[]
language sql immutable strict parallel safe as $$ select array(select hashtextextended(entry, 0) from unnest(p_entries) entry) $$;
-- Whoever writes a row of an indexed table runs this function.
grant execute on function public.item_search_hashes(text[]) to public;
