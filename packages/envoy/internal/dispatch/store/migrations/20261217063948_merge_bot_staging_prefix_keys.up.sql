-- 20261217063948_merge_bot_staging_prefix_keys.up.sql
--
-- merge_bot_staging_prefix_keys(members) is every ordered prefix of a staging's members, shortest
-- first, each written as merge_bot_staging_prefixes.prefix_key writes it: the JSON array of the
-- prefix's [number, head] pairs, as text. The next migration indexes it on merge_bot_stagings, so
-- the tree check's lookup of a passed staging by its exact group or by a prefix of a larger one
-- (mergebotstore.Store.PassedStagingFor) reads the staging itself, and merge_bot_staging_prefixes,
-- a copy that merge_bot_index_staging_prefixes derives from the same members, is read by no build
-- after the release before this one. Its trigger stays, in the database, so that table stays
-- current for that release until a later one drops it.
--
-- Immutable, since an index expression must be: it reads its argument alone, and every function it
-- calls is immutable. It makes a function and reads and locks no table. Rollback is an image
-- rollback.
create function public.merge_bot_staging_prefix_keys(members jsonb) returns text[]
language sql immutable parallel safe as $$
    select coalesce(array_agg(
        (select jsonb_agg(jsonb_build_array((m->>'number')::int, m->>'head') order by ord)
         from jsonb_array_elements(members) with ordinality as entries(m, ord) where ord < n)::text -- CONTROL M-l: the whole group's prefix dropped
        order by n), '{}')
    from generate_series(1, jsonb_array_length(members)) as prefixes(n)
$$;
