-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A batch holds up to 64 pull requests, and the heads of 55 exceed what a row of an index holds. So these keys name the
-- numbers alone, and each reader compares the heads.
-- squawk-ignore require-concurrent-index-deletion
drop index public.merge_bot_stagings_unknown_unit, public.merge_bot_stagings_unknown_prefix,
    public.merge_bot_stagings_cooldown, public.merge_bot_stagings_unit_cooldown;
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_unit
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown';
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_prefix
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown' and unit_count = 1;
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_cooldown
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null;
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unit_cooldown
    on public.merge_bot_stagings (repo, (jsonb_path_query_array(members, '$[*].number')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null and unit_count = 1;
-- A built batch is found by its first members.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_member_prefixes
    on public.merge_bot_stagings using gin (public.merge_bot_member_keys(members))
    where sha is not null;
-- A changed pull request must find its rows of merge_bot_stagings without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_pull_requests
    on public.merge_bot_stagings using gin ((jsonb_path_query_array(members, '$[*].number') || jsonb_path_query_array(members, '$[*].lower')) jsonb_path_ops);
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_sha
    on public.merge_bot_stagings (sha);
