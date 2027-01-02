-- 20270102102101_owner_session_records.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as: it loses every owner's
-- record of a session, which each owner sends again. The last statement deletes the migration's
-- version row, so the next boot of a release that carries it applies it again.
set local lock_timeout = '500ms';
drop table if exists public.owner_session_records;
delete from schema_migrations where version = 20270102102101;
