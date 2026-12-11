-- Index ordered staging-member prefixes for exact-group and earlier-group tree
-- checks. The nullable marker tracks passed stagings whose head checks are pending.
-- Rollout: expand bot-only staging state; older builds ignore the new column and
-- index. The trigger indexes later builds, and the backfill reads every built
-- staging already present. Apply before stage/land activation, while production
-- remains off/print, so no production staging history needs this backfill.
alter table merge_bot_stagings add column tree_heads_recorded_at timestamptz;
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_tree_heads_pending on merge_bot_stagings (repo, ended_at, id)
where ended_at is not null and verdict in ('passed', 'lands') and tree_heads_recorded_at is null;

create table merge_bot_staging_prefixes (
    repo text not null,
    prefix_key text not null,
    staging uuid not null,
    -- Prefix length is bounded by jsonb_array_length, which returns integer.
    -- squawk-ignore prefer-bigint-over-int
    prefix_length int not null,
    is_whole boolean not null,
    primary key (repo, prefix_key, staging),
    foreign key (repo, staging) references merge_bot_stagings (repo, id) on delete cascade
);

create function merge_bot_index_staging_prefixes() returns trigger language plpgsql as $$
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

create trigger merge_bot_staging_prefix_index after insert or update of sha on merge_bot_stagings
for each row execute function merge_bot_index_staging_prefixes();

-- Populate built rows if this version follows a server that already staged groups.
insert into merge_bot_staging_prefixes (repo, prefix_key, staging, prefix_length, is_whole)
select s.repo,
    (select jsonb_agg(jsonb_build_array((m->>'number')::int, m->>'head') order by ord)
     from jsonb_array_elements(s.members) with ordinality as entries(m, ord) where ord <= n)::text,
    s.id, n, n = jsonb_array_length(s.members)
from merge_bot_stagings s cross join lateral generate_series(1, jsonb_array_length(s.members)) as prefixes(n)
where s.sha is not null;
