-- 20261105093505_user_agent_thread_dismissed.up.sql
-- replaces: 20261105093505_user_agent_thread_dismissed.up.sql sha256:351069b729ca23455cc34293c59585500b4d0bcc69f4b4b339c8848e7edbd550
--
-- INFRA-450: the Inbox's Agent rows are one-off messages a person sent an agent session, read
-- straight from messages rather than from a row of their own (inbox/inboxsql/agents.go,
-- MyAgentRootFilter), so a dismissal of one has nowhere to live. This table is that mark: one row
-- per person per dismissed root message, keyed on the login the Inbox reads by
-- (model.CanonicalLogin, as user_agent_read is keyed; user_agent_state, the Clear, keys on the
-- raw actor id) and the root message's id.
--
-- A later reply from the session brings the thread back: 20261105093507 clears the mark in that
-- reply's own transaction, as user_threads_record clears a Reply thread's, so a mark existing is
-- what "dismissed" means here and no read compares two times (inbox/inboxsql/agents.go,
-- MyAgentDismissedRoot). A dismiss of a thread that came back writes its row again, the one the
-- trigger deleted.
--
-- The key is (message_id, login) rather than (login, message_id), which is the one order that
-- leaves this table two indexes instead of three. Three kinds of statement decide that order. A
-- dismiss, its row lock and a restore name both columns, so either order answers them. Every read
-- of one person's marks narrows to the login first, which the index below answers: the Inbox's
-- own reads ask for that person's whole set (inbox/inboxsql/agents.go, myAgentDismissedRootSet),
-- which it answers index-only. And 20261105093507's trigger deletes by the root alone - the reply
-- that brings a thread back does not name whoever dismissed it - which only an index with
-- message_id leading can read: under the other order every session reply would scan the table,
-- one row per person per Agent thread they hold dismissed, 10,000 of them for the one person of
-- the seed of TestDismissedScaleHoldsTheInboxsReads (api/inbox_dismissed_scale_test.go).
--
-- The index is the Dismissed view's read: the login it narrows to, then the order it answers in
-- and the cursor it resumes from (newest dismissal first, ties by message id descending), so one
-- index scan answers a page of 200 with no sort.
--
-- A create table and its index take ACCESS EXCLUSIVE on a relation no other transaction can see
-- yet, since the table does not exist until this migration commits: no reader and no writer of any
-- existing table waits and nothing is backfilled. There is no foreign key to
-- messages, as user_threads has none to the threads it names: no production code deletes a message
-- row (only tests do), and a harness that empties messages with `truncate messages cascade` leaves
-- this table's rows, since no foreign key carries the cascade here.
--
-- Measured on this pod's test database: user_threads, the table the Inbox's other half reads, held
-- 24 rows after the api suite's Inbox seeds, the largest any one test's database held while
-- `go test ./internal/dispatch/api/ -run 'InboxRead|Replies|InboxRows'` ran (sampled every 0.3 s).
-- This table is created empty whatever that count is, here and in production.
--
-- Migrations `20261105093500_user_threads_dismissed_at` through
-- `20261105093507_user_agent_thread_dismissed_clear` are the Inbox's dismissal: a thread stays in a
-- person's Inbox, read or not, until they dismiss it.
--
-- `user_agent_thread_dismissed` holds `login`, `message_id` and `dismissed_at`. Its Dismissed index
-- is on `(login, dismissed_at desc, message_id desc)`.
--
-- Each up-file of 20261105093500 through 20261105093507 names the lock it takes and a row count
-- measured on a test database.
-- replaces: 20261105093505_user_agent_thread_dismissed.up.sql sha256:392d51731e24add0006f851afbd5c2cbd6bff58ec5f2d14496f8145c91cbbeed
-- replaces: 20261105093505_user_agent_thread_dismissed.up.sql sha256:932f95dba392c8283762e9ab9e72e60ea4cb36d5ad9baf1e42f06d08d1e6f95f
create table user_agent_thread_dismissed (
  login        text not null,
  message_id   uuid not null,
  dismissed_at timestamptz not null,
  primary key (message_id, login)
);

create index user_agent_thread_dismissed_login_dismissed_at
  on user_agent_thread_dismissed (login, dismissed_at desc, message_id desc);
