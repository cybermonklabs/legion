-- 20261227170008_comments_broadcast_id_fkey.down.sql
--
-- The rollback an operator runs by hand, before 20261227170000's.
alter table comments drop constraint comments_broadcast_id_fkey;
