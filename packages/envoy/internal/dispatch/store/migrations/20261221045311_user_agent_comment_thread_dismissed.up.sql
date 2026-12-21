-- 20261221045311_user_agent_comment_thread_dismissed.up.sql
--
-- A person's dismissal of a direct conversation whose root is a comment, one row per person per
-- dismissed root, as user_agent_thread_dismissed (20261105093505) holds a dismissal of a direct
-- conversation whose root is a message. A table of its own rather than a comment column beside
-- message_id, since both tables are keyed by the root's id and a column beside it would make a
-- row hold either id and change the key.
--
-- It is keyed and indexed as user_agent_thread_dismissed is, for the same reads: the key
-- (comment_id, login) serves a dismiss, a restore, and the delete by the root alone that a
-- session's reply makes (20261221045312); the index serves the Dismissed view's page of one
-- person's marks, newest first. There is no foreign key to comments, as user_agent_thread_dismissed
-- has none to messages.
--
-- Creating the table and its index takes ACCESS EXCLUSIVE on relations no other transaction can
-- see yet, so nothing waits and nothing is backfilled. The release before this one neither reads
-- nor writes the table. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table user_agent_comment_thread_dismissed (
  comment_id   uuid not null,
  login        text not null,
  dismissed_at timestamptz not null,
  primary key (comment_id, login)
);

create index user_agent_comment_thread_dismissed_login_dismissed_at
  on user_agent_comment_thread_dismissed (login, dismissed_at desc, comment_id desc);
