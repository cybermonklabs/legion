-- A hash names each leading part of a batch's members, because the text of 51 pull requests and their heads exceeds what
-- a row of an index holds. Two parts can share a hash, so a lookup also compares the numbers and the heads. This finds
-- the built batches of repository $1 that begin with the members $2:
--
--   select id from public.merge_bot_stagings
--   where repo = $1 and sha is not null
--     and public.merge_bot_member_keys(members) @> array[(public.merge_bot_member_keys($2::jsonb))[jsonb_array_length($2::jsonb)]]
--     and jsonb_path_query_array(members, '$[0 to $n].number', jsonb_build_object('n', jsonb_array_length($2::jsonb) - 1))
--       = jsonb_path_query_array($2::jsonb, '$[*].number')
--     and jsonb_path_query_array(members, '$[0 to $n].head', jsonb_build_object('n', jsonb_array_length($2::jsonb) - 1))
--       = jsonb_path_query_array($2::jsonb, '$[*].head')
create function public.merge_bot_member_keys(members jsonb) returns text[]
language sql immutable parallel safe as $$
    select coalesce(array_agg(md5(prefix) order by ord), '{}'::text[])
    from (
        select ord, string_agg((m->>'number') || ':' || (m->>'head'), ',') over (order by ord) as prefix
        from jsonb_array_elements(members) with ordinality as entries(m, ord)
    ) keyed
$$;
