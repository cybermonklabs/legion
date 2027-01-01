-- Persist consecutive infrastructure-ending levels for exact ordered member
-- numbers and heads. mergebotstore.nextStagingCooldownCount caps the level at
-- four. Store.EndStaging and Store.EndStalledStaging save it with the ending.
-- Store.StagingCooldown and Store.StagingUnitCooldown read database-time retry
-- deadlines, independent of main. A non-infrastructure ending resets the level.
-- Backfill existing ending levels and rebuild unknown-hold indexes for unknown
-- results only. The cooldown indexes serve exact-head ending and reset lookups.
-- Rollout: add a defaulted column before the new cooldown readers and writers run.
-- Keep stage/land inactive while upgrading writers that do not maintain this
-- count. Production stays off/print until cutover approval.
-- mergebotstore.nextStagingCooldownCount and this backfill cap the count at four.
-- squawk-ignore prefer-bigint-over-int
alter table merge_bot_stagings add column cooldown_count integer not null default 0;

-- Preserve consecutive ending levels for any existing exact-head history.
with endings as (
    select repo,id,verdict,ended_at,
        jsonb_path_query_array(members,'$[*].number') as numbers,
        jsonb_path_query_array(members,'$[*].head') as heads,
        sum(case when verdict in ('stalled','cancelled_three_times') then 0 else 1 end)
            over(partition by repo,jsonb_path_query_array(members,'$[*].number'),jsonb_path_query_array(members,'$[*].head') order by ended_at,id) as reset_group
    from merge_bot_stagings where ended_at is not null
), levels as (
    select repo,id,row_number() over(partition by repo,numbers,heads,reset_group order by ended_at,id) as level
    from endings where verdict in ('stalled','cancelled_three_times')
)
update merge_bot_stagings s set cooldown_count=least(4,levels.level)::int
from levels where s.repo=levels.repo and s.id=levels.id;

-- This release creates the staging table; no released binary uses this index.
-- squawk-ignore require-concurrent-index-deletion
drop index merge_bot_stagings_unknown_unit;
-- This release creates the staging table; no released binary uses this index.
-- squawk-ignore require-concurrent-index-deletion
drop index merge_bot_stagings_unknown_prefix;
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_unit on merge_bot_stagings
    (repo,(jsonb_path_query_array(members,'$[*].number')),(jsonb_path_query_array(members,'$[*].head')),ended_at desc,id desc)
    include(base_sha) where verdict='unknown';
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_prefix on merge_bot_stagings
    (repo,(jsonb_path_query_array(members,'$[*].number')),(jsonb_path_query_array(members,'$[*].head')),ended_at desc,id desc)
    include(base_sha) where verdict='unknown' and unit_count=1;

-- A non-infrastructure result resets the consecutive cooldown sequence.
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_cooldown on merge_bot_stagings
    (repo,(jsonb_path_query_array(members,'$[*].number')),(jsonb_path_query_array(members,'$[*].head')),ended_at desc,id desc)
    include(verdict,cooldown_count) where ended_at is not null;
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unit_cooldown on merge_bot_stagings
    (repo,(jsonb_path_query_array(members,'$[*].number')),(jsonb_path_query_array(members,'$[*].head')),ended_at desc,id desc)
    include(verdict,cooldown_count) where ended_at is not null and unit_count=1;
