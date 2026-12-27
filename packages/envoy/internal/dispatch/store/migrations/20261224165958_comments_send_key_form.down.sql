-- 20261224165958_comments_send_key_form.down.sql
--
-- The rollback an operator runs by hand. Dropping the column drops its check and its default with
-- it, and each comment's sends then go under the one key of its mention.
alter table comments drop column send_key_form;
