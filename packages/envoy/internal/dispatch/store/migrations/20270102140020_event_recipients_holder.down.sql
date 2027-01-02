-- 20270102140020_event_recipients_holder.down.sql
--
-- The normal way back behind this release is the image alone: the build before reads none of the column.
-- Once this file has run, a take-back of an answer that reached a role goes to the role's holder of the
-- time alone, as it did before this release.
set local lock_timeout = '500ms';

drop table public.outbox_answer_take_backs;
drop table public.outbox_kept_answer_forwards;
alter table public.outbox_kept_expiry_cursor
    drop column answer_forward_sequence,
    drop column answer_forward_stream_id;
alter table public.event_recipients drop column holders;

delete from schema_migrations where version = 20270102140020;
