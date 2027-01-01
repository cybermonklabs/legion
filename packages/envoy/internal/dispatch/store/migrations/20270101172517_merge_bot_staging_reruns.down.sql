-- The release before this one never reads the table. A staging whose rerun was pending then reads as a
-- push whose run failed, which that release judges. The next boot of a release with 20270101172517
-- makes the table again, empty, so this file deletes that row.
drop table merge_bot_staging_reruns;
delete from schema_migrations where version = 20270101172517;
