-- A side question that the writer's listener could not take, because it has no routine route, a gateway
-- answered for it without the routine header, or nothing answered the connection
-- (dispatchenvoy.ErrControllerDeliveryUnavailable), stays owed until model.IntentMaxRetryAge, 24 hours, after
-- the definition's creation, not only for the 60 s wait (core.SideQuestionWait); once it is sent, the wait for
-- the writer's answer runs from that send.
--   side_question_unavailable_at  when a send of the question first failed so. Null for a question that no send
--                                 failed so, and set to null again when the question is settled unsent.
--   side_question_sent_at         when such a question was sent at last. Null for a question that no send failed so,
--                                 whose wait runs from created_at as before.
--   side_question_writer          the writer session and the question of such a question. The sweep of a release
--   side_question_text            before this one settles every owed question unsent 60 s after its creation and
--                                 sets writer and agent_question to null; from these two this release asks the
--                                 question again while side_question_unavailable_at is set, side_question_sent_at
--                                 is null and the intent day has not ended.
--
-- Every row stored before this migration holds null in each column, and so does each row the release before this
-- one stores beside it: its insert names its columns, and its updates name none of these.
--
-- Locks: ACCESS EXCLUSIVE on definitions, for a write of the catalog alone: nullable columns with no default rewrite
-- and read no row. Each Define inserts a row, and each insert queues behind the lock request while it waits, so the
-- lock_timeout is short. Where it runs out, the attempt rolls back and lets go of its locks, and the runner tries the
-- migration again after a pause, within its budget (pgmigrate.LockTimeoutRetryBudget).
-- Rollback: an image rollback alone; this file's .down.sql drops the columns.
set local lock_timeout = '500ms';
alter table definitions
  add column side_question_unavailable_at timestamptz,
  add column side_question_sent_at timestamptz,
  add column side_question_writer text,
  add column side_question_text text;
grant select (side_question_unavailable_at, side_question_sent_at, side_question_writer, side_question_text)
  on definitions to dispatch_reader;
