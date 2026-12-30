-- 20261230200000_delivery_intents_comment_relay_first_tried_at.down.sql
--
-- The rollback an operator runs by hand. No receipt written after it says that a message frame
-- brought its post, so an answers read without targeted_comments lists the post as a comment.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the column, so
-- the next upgrade grants that again.
alter table delivery_intents drop column comment_relay_first_tried_at;
delete from public.schema_migrations where version in (20261230200000, 20261230200120);
