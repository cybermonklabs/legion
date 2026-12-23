-- 20261223091215_outbox_role_undelivered_notes_copy.up.sql
--
-- The copy of each posted role-undelivered note's post to its comment column:
-- outbox_role_undelivered_notes.comment_id takes the message_id beside it (20261223091017), the same
-- id, so release 1 reads the note's post as the comment it is. A row whose comment_id already holds
-- it is not written.
--
-- It runs under the mirroring guard, so the notes' mirror (20261223091121) fires nothing back. The
-- update takes ROW EXCLUSIVE on outbox_role_undelivered_notes and the row lock of each row it
-- writes, which a base write of that note waits on until this migration commits. Half a second,
-- shorter than deadlock_timeout, makes a lock cycle with a base transaction end as a lock timeout
-- (55P03), which the runner retries within its budget (internal/pgmigrate/doc.go). The release
-- before this one reads message_id alone.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

update outbox_role_undelivered_notes set comment_id = message_id
where message_id is not null and comment_id is distinct from message_id;
