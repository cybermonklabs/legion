-- This fails while an ended batch of more than 54 pull requests is stored: its heads do not fit the keys that come back.
-- A deleted batch can count until a vacuum of the table has removed it.
set local lock_timeout = '500ms';
drop index public.merge_bot_stagings_unknown_unit, public.merge_bot_stagings_unknown_prefix,
    public.merge_bot_stagings_cooldown, public.merge_bot_stagings_unit_cooldown;
create index merge_bot_stagings_unknown_unit on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown';
create index merge_bot_stagings_unknown_prefix on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (base_sha) where verdict = 'unknown' and unit_count = 1;
create index merge_bot_stagings_cooldown on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null;
create index merge_bot_stagings_unit_cooldown on public.merge_bot_stagings
    (repo, (jsonb_path_query_array(members, '$[*].number')), (jsonb_path_query_array(members, '$[*].head')), ended_at desc, id desc)
    include (verdict, cooldown_count) where ended_at is not null and unit_count = 1;
drop index public.merge_bot_stagings_member_prefixes;
drop index public.merge_bot_stagings_pull_requests;
drop index public.merge_bot_stagings_sha;
