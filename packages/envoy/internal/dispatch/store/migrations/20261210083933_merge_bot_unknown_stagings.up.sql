-- census: 20261210083933_merge_bot_unknown_stagings.census.sql
-- Unknown and stalled units retain diagnostic context without departure rows.
alter table merge_bot_stagings
    add column unknown_reason text,
    add column hold_count integer not null default 0,
    add column unit_count integer generated always as
        (jsonb_array_length(jsonb_path_query_array(members, '$[*] ? (!exists(@.lower) || @.lower == 0)'))) stored;

-- The hold lookup reads at most three rows of one unit, never repository history.
create index merge_bot_stagings_unknown_unit on merge_bot_stagings
    (repo,
     (jsonb_path_query_array(members, '$[*].number')),
     (jsonb_path_query_array(members, '$[*].head')),
     ended_at desc, id desc)
    include (base_sha)
    where verdict in ('unknown', 'stalled', 'cancelled_three_times');

create index merge_bot_stagings_unknown_prefix on merge_bot_stagings
    (repo,
     (jsonb_path_query_array(members, '$[*].number')),
     (jsonb_path_query_array(members, '$[*].head')),
     ended_at desc, id desc)
    include (base_sha)
    where verdict in ('unknown', 'stalled', 'cancelled_three_times') and unit_count=1;
