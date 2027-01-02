-- 20270102083009_text_editions_keys_always.down.sql — an operator runs this by hand. No release asks for it: an image
-- rollback needs no down file.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
alter table public.text_editions enable trigger zz_row_security_stamp;
alter table public.text_editions enable trigger zz_row_security_stamp_unfilled;
delete from schema_migrations where version = 20270102083009;
