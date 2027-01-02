-- Never run it after 20270102070004, which drops merge_bot_staging_prefixes: it succeeds, and then no built batch can be written.
--
-- Run it before the down file of 20261229060000, which grants EXECUTE on merge_bot_index_staging_prefixes() and fails
-- while that function is gone.
--
-- Only a build that checks the groups of GitHub's merge queue reads what the trigger writes. A batch that was built while
-- the trigger was gone keeps no rows, and such a build finds no tested tree for it.
--
-- PUBLIC gets no EXECUTE on the function, as 20261229060000 leaves it.
--
-- Writes to merge_bot_stagings queue behind the lock that create trigger waits for, so the wait ends after 500 ms. Run
-- the file again when it does.
set local lock_timeout = '500ms';

create function public.merge_bot_index_staging_prefixes() returns trigger language plpgsql as $$
begin
    if new.sha is null then
        return new;
    end if;
    insert into merge_bot_staging_prefixes (repo, prefix_key, staging, prefix_length, is_whole)
    select new.repo,
        (select jsonb_agg(jsonb_build_array((m->>'number')::int, m->>'head') order by ord)
         from jsonb_array_elements(new.members) with ordinality as entries(m, ord) where ord <= n)::text,
        new.id, n, n = jsonb_array_length(new.members)
    from generate_series(1, jsonb_array_length(new.members)) as prefixes(n)
    on conflict do nothing;
    return new;
end
$$;
revoke execute on function public.merge_bot_index_staging_prefixes() from public;

create trigger merge_bot_staging_prefix_index after insert or update of sha on public.merge_bot_stagings
for each row execute function public.merge_bot_index_staging_prefixes();

delete from public.schema_migrations where version = 20270101032400;
