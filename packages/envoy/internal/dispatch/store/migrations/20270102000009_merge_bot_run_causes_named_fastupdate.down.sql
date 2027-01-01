set local lock_timeout = '500ms';
alter index public.merge_bot_run_causes_named reset (fastupdate);
delete from public.schema_migrations where version = 20270102000009;
