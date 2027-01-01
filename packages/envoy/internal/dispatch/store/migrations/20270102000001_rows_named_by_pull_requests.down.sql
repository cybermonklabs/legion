set local lock_timeout = '500ms';
drop index public.merge_window_merge_groups_open;
drop index public.merge_window_merge_groups_base;
drop index public.merge_bot_stagings_commits;
delete from public.schema_migrations where version = 20270102000001;
