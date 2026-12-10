-- census: 20261210093730_merge_bot_staging_authority.census.sql
create index merge_bot_stagings_authority on merge_bot_stagings (repo,ended_at desc,id desc)
where ended_at is not null and verdict in ('passed','lands','leaves','splits','conflict');
