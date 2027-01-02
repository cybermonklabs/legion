-- 20261230200008_comments_broadcast_id_fkey.down.sql
--
-- The rollback an operator runs by hand, before 20261230170000's.
alter table comments drop constraint comments_broadcast_id_fkey;
delete from public.schema_migrations where version = 20261230200008;
