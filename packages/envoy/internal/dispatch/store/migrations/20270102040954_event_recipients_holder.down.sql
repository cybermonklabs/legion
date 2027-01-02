-- 20270102040954_event_recipients_holder.down.sql
--
-- The normal way back behind this release is the image alone: the build before reads none of the column.
-- Once this file has run, a take-back of an answer that reached a role goes to the role's holder of the
-- time alone, as it did before this release.
set local lock_timeout = '500ms';

alter table public.event_recipients drop column holder;

delete from schema_migrations where version = 20270102040954;
