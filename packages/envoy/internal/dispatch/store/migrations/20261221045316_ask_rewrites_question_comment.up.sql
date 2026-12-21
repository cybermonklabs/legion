-- 20261221045316_ask_rewrites_question_comment.up.sql
--
-- ask_rewrites.question_comment is the comment that holds the side question Dispatch sent the
-- asking session about an ask's rewrite, beside question_message (20261119050006), the message
-- that held it when side questions were messages. A run names one or the other. Like
-- question_message it has no foreign key: the side question is read by its id and nothing deletes
-- it.
--
-- The column is nullable with no default, a catalog change that rewrites no row, and takes ACCESS
-- EXCLUSIVE on ask_rewrites, which only an ask's rewrite writes, for the moment of the catalog
-- write. The release before this one names its columns in every statement, so it serves on this
-- schema. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

alter table ask_rewrites add column question_comment uuid;
