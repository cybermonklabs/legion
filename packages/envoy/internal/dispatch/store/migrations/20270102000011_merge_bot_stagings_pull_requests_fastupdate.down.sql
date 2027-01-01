set local lock_timeout = '500ms';
alter index public.merge_bot_stagings_pull_requests reset (fastupdate);
delete from public.schema_migrations where version = 20270102000011;
