-- 20270102123011_outbox_kept_expiry_cursor_forward_place.up.sql
--
-- The place of the outbox's read of the listener's forward notices (bus.KeptCopyForwarded, read in
-- internal/dispatch/outbox/role_forward_notices.go) in Envoy's stream, in the one row that holds the
-- place of its read of the expiry notices:
--
--   outbox_kept_expiry_cursor.forward_sequence   the stream sequence of the last forward notice the
--                                                outbox read
--   outbox_kept_expiry_cursor.forward_stream_id  the identity of the stream that sequence counts in
--
-- Null, both, on the row stored before this migration and on a row the release before it writes:
-- the outbox reads that as no forward notice read, and reads them from the stream's first. The
-- forward read writes and sets back these two columns alone, and the expiry read sequence and
-- stream_id alone, so each keeps its own place when the other starts again for a new stream. A
-- forward notice recorded where the table holds no row inserts one with sequence 0 in the stream the
-- notice counts in, which the expiry read takes as no expiry notice read.
--
-- The release before names sequence and stream_id alone, in its read, its set-back and its insert,
-- whose update on a conflict sets only those two, so it runs over this schema unchanged, leaves the
-- forward place as it stands, and rolling back past it is an image rollback alone.
--
-- No stored row can fail the statement: the columns are nullable with no default, so the statement
-- writes the catalog alone. It takes outbox_kept_expiry_cursor ACCESS EXCLUSIVE, which it holds
-- until the migration's transaction commits, and waits at most 3 s for that lock behind a holder
-- (lock_timeout), so it does not hold up the outbox's reads of the notices behind it for longer; the
-- runner takes a refusal (SQLSTATE 55P03) as a lock timeout and runs the migration again, within its
-- retry budget (pgmigrate.RetryLockTimeouts).
set local lock_timeout = '3s';
alter table outbox_kept_expiry_cursor
  add column forward_sequence bigint,
  add column forward_stream_id text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (forward_sequence, forward_stream_id) on public.outbox_kept_expiry_cursor to dispatch_reader;
  end if;
end
$$;
