-- 20270102022904_outbox_kept_expiry_cursor_forward_place.down.sql
--
-- The normal way back behind this release is the image alone: the build before does not read the
-- columns. This file drops them, so run it only once no running build reads or writes them.
set local lock_timeout = '3s';
alter table outbox_kept_expiry_cursor
  drop column forward_sequence,
  drop column forward_stream_id;
delete from schema_migrations where version = 20270102022904;
