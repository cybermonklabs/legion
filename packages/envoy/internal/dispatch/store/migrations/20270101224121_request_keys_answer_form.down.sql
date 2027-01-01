-- 20270101224121_request_keys_answer_form.down.sql
--
-- Roll every image back past the release that writes the column first: its claim of a key names it.
-- Locks: ACCESS EXCLUSIVE on request_keys, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
alter table public.request_keys drop column answer_form;
delete from public.schema_migrations where version = 20270101224121;
