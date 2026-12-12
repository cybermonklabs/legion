-- Unknown and stalled units retain diagnostic context without departure rows.
alter table merge_bot_stagings
    add column unknown_reason text,
    -- mergebotstore.nextStagingHoldCount caps this count at three.
    -- squawk-ignore prefer-bigint-over-int
    add column hold_count integer not null default 0,
    -- jsonb_array_length returns integer; this release creates the unwritten table.
    -- squawk-ignore prefer-bigint-over-int, adding-field-with-default
    add column unit_count integer generated always as
        (jsonb_array_length(jsonb_path_query_array(members, '$[*] ? (!exists(@.lower) || @.lower == 0)'))) stored;

-- The hold lookup reads at most three rows of one unit, never repository history.
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_unit on merge_bot_stagings
    (repo,
     (jsonb_path_query_array(members, '$[*].number')),
     (jsonb_path_query_array(members, '$[*].head')),
     ended_at desc, id desc)
    include (base_sha)
    where verdict in ('unknown', 'stalled', 'cancelled_three_times');

-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unknown_prefix on merge_bot_stagings
    (repo,
     (jsonb_path_query_array(members, '$[*].number')),
     (jsonb_path_query_array(members, '$[*].head')),
     ended_at desc, id desc)
    include (base_sha)
    where verdict in ('unknown', 'stalled', 'cancelled_three_times') and unit_count=1;
