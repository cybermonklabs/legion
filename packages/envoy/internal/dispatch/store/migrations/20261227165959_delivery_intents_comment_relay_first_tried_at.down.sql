-- 20261227165959_delivery_intents_comment_relay_first_tried_at.down.sql
--
-- The rollback an operator runs by hand. No receipt written after it says that a message frame
-- brought its post, so an answers read without targeted_comments lists the post as a comment.
alter table delivery_intents
  drop column direct_post_form,
  drop column comment_relay_first_tried_at;
