create function public.merge_bot_member_keys(members jsonb) returns text[]
language sql immutable parallel safe as $$
    select coalesce(array_agg(prefix order by n), '{}'::text[])
    from (
        select n,
            (select jsonb_agg(jsonb_build_array((m->>'number')::int, m->>'head') order by ord)
             from jsonb_array_elements(members) with ordinality as entries(m, ord)
             where ord <= n)::text as prefix
        from generate_series(1, jsonb_array_length(members)) as prefixes(n)
    ) keyed
$$;
