-- 20261212184321_legion_event_cursors_stream_seq.up.sql — where in the notification stream a Legion
-- project's cursor stands, and the trigger that forgets it where a write of an earlier build moves
-- the cursor in a way that position no longer answers.
--
-- The Legion state intake (internal/dispatch/legion) takes each daemon's state messages from a
-- durable of the notification stream, one project's at a time on that project's runner, at most 16
-- waiting there. A message that arrives while 16 wait is acknowledged beside the runner unapplied,
-- and a message whose first sequence is past the cursor's next one calls for a whole read, which
-- records the daemon's snapshot and so keeps only the last value of each field the messages between
-- moved. The stream still holds those messages, for 72 hours, so the intake reads them back in their
-- order before it makes such a read (legion's Intake.fill): from the stream sequence after
-- stream_seq through the stream's last message on the subject, each judged and taken as its
-- delivery would be.
--
-- stream_seq is a stream sequence such that every state message of the cursor's store past
-- last_seq is stored after it, and null where the cursor names none, as every row stored before
-- this migration does; no message is read back for a null:
-- - a batch that moves the cursor with a message at stream sequence q sets it to the greater of
--   its value and q (legion's takeMessage): the daemon publishes its messages in sequence order, so
--   each message past that batch's sequence is stored after q;
-- - a whole read that moves the cursor to its snapshot sets it to the latest of the stream's last
--   sequence on the state lanes, read before the read began (legion's readWhole): every message
--   past the snapshot was committed after the daemon took it, so it was stored after that moment;
--   the last message its replay recorded or passed as one the snapshot holds; and, where the
--   snapshot is of the cursor's store, the value it had. Where none of them is known it sets null;
-- - a read that keeps the cursor, a failed read, a read the intake cut short and its late answer
--   leave it as it is;
-- - a write of the project's Legion setting that resets the cursor sets it null.
-- stream_subject is the state lane (notifications.legion.<token>.state) of the message that set
-- stream_seq last, which a read back that no message asks for scans in place of every project's
-- lanes; null for none. A whole read that finds another store or another daemon than the cursor
-- held sets it null, as a reset does.
--
-- The release before this one never names either column, so its writes leave them as they are. A
-- stream_seq below the one a write of this release would set stays true, since every message past
-- last_seq is stored after it all the same, and most writes of that release move last_seq forward.
-- Three of them do not: a read that takes last_seq back (a daemon whose counter went back), a read
-- that finds another store, and a write of the setting that makes the cursor follow no daemon. After
-- any of them, messages past the new last_seq can be stored before stream_seq, or be another store's
-- on another lane. So legion_event_cursors_stream_seq_stale, a trigger before updates naming
-- last_seq, state_id or state_url,
-- sets both columns null where the update takes last_seq back, from a value to a lower one or to
-- none, or changes state_id or state_url, while it leaves stream_seq as it was: an update of this
-- release that moves the cursor so sets stream_seq itself (legion's cursor.afterRead and
-- cursor.reset), and where the value it sets is the one the row held, the trigger's null costs only
-- a read of the daemon whole where the stream could have been read back. An insert names the
-- columns itself, or leaves them null.
--
-- Expand only (cmd/dispatch/README.md, "Database migrations"): two nullable columns with no default
-- are catalog changes that rewrite no row, and the trigger reads and writes only the row its update
-- writes. The ALTER takes ACCESS EXCLUSIVE on legion_event_cursors for the catalog write alone, and
-- the trigger's creation SHARE ROW EXCLUSIVE, under the runner's lock_timeout (pgmigrate.LockTimeout,
-- 5 s). Rolling back past it is an image rollback alone: the release before neither reads nor
-- writes the columns, and the trigger only clears them.
alter table legion_event_cursors add column stream_seq bigint, add column stream_subject text;

create function legion_event_cursors_stream_seq_stale() returns trigger
language plpgsql as $$
begin
  if new.stream_seq is not distinct from old.stream_seq
    and (new.state_url is distinct from old.state_url
      or new.state_id is distinct from old.state_id
      or (old.last_seq is not null and (new.last_seq is null or new.last_seq < old.last_seq))) then
    new.stream_seq := null;
    new.stream_subject := null;
  end if;
  return new;
end
$$;

create trigger legion_event_cursors_stream_seq_stale
  before update of last_seq, state_id, state_url on legion_event_cursors
  for each row
  execute function legion_event_cursors_stream_seq_stale();
