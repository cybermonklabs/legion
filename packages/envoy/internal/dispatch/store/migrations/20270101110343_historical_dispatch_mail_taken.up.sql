-- A copy that Dispatch released from historical mail custody is delivered once its recipient session took it,
-- not once the session's consumer moved past it: a listener acknowledges a copy it drops as well. The session's
-- listener reports the take after the session answered the copy (bus.ControllerHistoricalMailTakenOperation).
--   taken_session   the session that took the released copy.
--   taken_sequence  the broker sequence of the copy it took.
--   taken_at        when Dispatch recorded the take.
-- Every row stored before this migration holds null in each column, and so does each row the release before
-- this one stores beside it: its writes name none of these columns.
--
-- Locks: ACCESS EXCLUSIVE on historical_dispatch_mail, for a write of the catalog and a check of its few rows:
-- nullable columns with no default rewrite no row.
-- Rollback: an image rollback alone; this file's .down.sql drops the columns.
set local lock_timeout = '3s';
alter table public.historical_dispatch_mail
  add column taken_session text,
  add column taken_sequence bigint check (taken_sequence > 0),
  add column taken_at timestamptz,
  add constraint historical_dispatch_mail_taken_check check (num_nonnulls(taken_session, taken_sequence, taken_at) in (0, 3));
grant select (taken_session, taken_sequence, taken_at) on public.historical_dispatch_mail to dispatch_reader;
