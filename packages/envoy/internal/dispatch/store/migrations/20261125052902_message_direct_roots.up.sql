-- 20261125052902_message_direct_roots.up.sql
--
-- Side table of each person's one-off root messages to an agent session, carrying whether the
-- author has dismissed that Agent thread:
--   message_id          the root message (messages.id), deleted with it on cascade;
--   author_login        lower(author->>'id'), the canonical login Inbox reads filter on;
--   target              the session target ('session:…');
--   agent_dismissed_at  the moment of the author's dismissal of the thread, the dismissed_at of the
--                       user_agent_thread_dismissed row naming the root and author_login, and null
--                       while no such row stands.
--
-- The Inbox's two states that answer every Agent row, state=inbox and state=unread
-- (api/replies_agent.go's myAgentInboxRoots and myAgentUnreadRoots), read the person's live roots
-- through message_direct_roots_live below, which holds only roots whose agent_dismissed_at is null
-- and reads no dismissed root and no dismissal mark. messages_direct_roots (0051) stays on messages
-- while the release before serves beside this build.
--
-- Creating this side table and its index takes SHARE ROW EXCLUSIVE on messages for the foreign key
-- and ZERO ACCESS EXCLUSIVE on messages. The new table holds no rows, so creating both the table
-- and message_direct_roots_live is catalog-only work and takes no lock on existing rows.
--
-- Its writers are the triggers 20261125053125 attaches: message_direct_roots_record on messages,
-- which records each new one-off root, and user_agent_thread_dismissed_root on
-- user_agent_thread_dismissed, which mirrors the author's mark onto agent_dismissed_at; that
-- migration also backfills every existing one-off root and its author's dismissal mark.
set local lock_timeout = '500ms';

create table message_direct_roots (
  message_id uuid primary key references messages (id) on delete cascade,
  author_login text not null,
  target text not null,
  agent_dismissed_at timestamptz
);

create index message_direct_roots_live
  on message_direct_roots (author_login, target)
  where agent_dismissed_at is null;
