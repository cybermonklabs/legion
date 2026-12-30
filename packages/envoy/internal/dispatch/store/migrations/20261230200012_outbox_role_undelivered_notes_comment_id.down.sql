-- The rollback an operator runs by hand. It adds the check back as 20261124134448 made it, which
-- reads every note and refuses where a posted note names a comment and no message: delete such a
-- note first.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the column, so
-- the next upgrade grants that again.
alter table outbox_role_undelivered_notes add constraint outbox_role_undelivered_notes_check
  check ((posted_at is null) = (message_id is null));
alter table outbox_role_undelivered_notes drop constraint outbox_role_undelivered_notes_posted_check;
alter table outbox_role_undelivered_notes drop column comment_id;
delete from public.schema_migrations where version in (20261230200012, 20261230200120);
