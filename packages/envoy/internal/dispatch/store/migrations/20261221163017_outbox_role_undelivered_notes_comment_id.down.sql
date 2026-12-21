-- The rollback an operator runs by hand. It adds the check back as 20261124134448 made it, which
-- reads every note and refuses where a posted note names a comment and no message: delete such a
-- note first.
alter table outbox_role_undelivered_notes add constraint outbox_role_undelivered_notes_check
  check ((posted_at is null) = (message_id is null));
alter table outbox_role_undelivered_notes drop constraint outbox_role_undelivered_notes_posted_check;
alter table outbox_role_undelivered_notes drop column comment_id;
