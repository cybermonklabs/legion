-- census: 20261210131804_merge_bot_stale_stack_exclusions.census.sql
create index merge_bot_staging_left_stale_stack on merge_bot_staging_left (repo,number,head)
where reason='stale_stack';
