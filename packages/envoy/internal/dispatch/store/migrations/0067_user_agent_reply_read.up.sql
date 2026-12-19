-- 0067_user_agent_reply_read.up.sql
-- replaces: 0067_user_agent_reply_read.up.sql sha256:ef422d754f2470898e3899dfc806cd85edeb228ac6fadd53e886c20e1d2af997
-- replaces: 0067_user_agent_reply_read.up.sql sha256:11c7d9452b1f97aa153852090b938e2b05cb42669a2b7834cddde56ef75c5aeb
-- The replies a human has read one by one, beside the per-session read mark (user_agent_read). A
-- read mark covers every reply up to a moment, which is right where a whole conversation is on
-- screen (an Agents row, the live view) and wrong where only some of a session's replies are: a
-- broadcast page shows each recipient's reply to that broadcast alone, and moving the session's
-- mark through it would also mark read an older reply to another message the human never saw. A
-- reply named here is read; every other reply is still judged against the session's mark
-- (api/unread_replies.go's unreadDirectRepliesCTE).
--
-- The login is canonical (lower case), like user_agent_read's (0051), so one person has one set
-- however their identity source spells their login. No foreign key to messages: the write checks
-- that each id is the session's own message, and a key would only lock messages for a table that
-- is empty when it is created. session_id is that session, the one whose read mark the write that
-- moves it prunes the row by: the primary key serves the unread count's lookup of one reply, and
-- the index the prune of one session's rows, which would otherwise read every row the login holds.
--
-- The broadcast page writes the marks by id for the replies it shows. The prune's index is on
-- `(login, session_id)`. Creating `user_agent_reply_read` touches no existing row.
create table user_agent_reply_read (
  login text not null,
  session_id text not null,
  reply_id uuid not null,
  primary key (login, reply_id)
);

create index user_agent_reply_read_session on user_agent_reply_read (login, session_id);
