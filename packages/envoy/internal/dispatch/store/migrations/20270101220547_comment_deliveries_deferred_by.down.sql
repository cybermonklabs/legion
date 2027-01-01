-- 20270101220547_comment_deliveries_deferred_by.down.sql
--
-- The normal way back behind this release is the image alone: the build before does not read the
-- column. This file drops it, so run it only once no running build reads or writes it.
set local lock_timeout = '3s';
alter table comment_deliveries
  drop constraint comment_deliveries_deferred_by_check,
  drop column deferred_by;
delete from schema_migrations where version = 20270101220547;
