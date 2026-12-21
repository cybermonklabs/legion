-- The rollback an operator runs by hand, after 20261221045312's: it drops every dismissal of a
-- direct conversation whose root is a comment, so each such conversation is back in its person's
-- Inbox.
drop table user_agent_comment_thread_dismissed;
