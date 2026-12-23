-- 20261223091017_outbox_role_undelivered_notes_comment_id.up.sql
--
-- outbox_role_undelivered_notes.comment_id is the comment that posted a note of events undelivered
-- to a role, beside message_id (20261124134448), the message that posted it when such notes were
-- messages. The table's check held that a posted note names its message and an unposted one names
-- none, (posted_at is null) = (message_id is null); outbox_role_undelivered_notes_posted_check
-- widens it to either column, so a posted note names its comment or its message, and an unposted
-- one names neither. The release before this one writes only message_id with posted_at, which the
-- wider check admits, so it serves on this schema.
--
-- The column is nullable with no default, a catalog change that rewrites no row. The new check is
-- added `not valid`, which reads no stored row: every stored row holds a null comment_id, so it
-- meets the new check where it met the old one. The old check (outbox_role_undelivered_notes_check)
-- is dropped after it. Each statement takes ACCESS EXCLUSIVE on outbox_role_undelivered_notes, which
-- only the outbox's role notes write, for the moment of the catalog write. Rolling back past it is
-- an image rollback while no note names a comment.
set local lock_timeout = '500ms';

alter table outbox_role_undelivered_notes add column comment_id uuid;

alter table outbox_role_undelivered_notes add constraint outbox_role_undelivered_notes_posted_check
  check ((posted_at is null) = (message_id is null and comment_id is null)) not valid;

-- The check above admits every row this one does.
-- squawk-ignore ban-drop-constraint
alter table outbox_role_undelivered_notes drop constraint outbox_role_undelivered_notes_check;
