-- 20261229122224_comment_write_receipts_forward.up.sql: a Send's write receipt only goes forward,
-- whichever build writes it.
--
-- This release ranks the receipt null < pending < unconfirmed < written = not_written and moves it
-- only to a higher rank (model.WriteReceiptStepSQL). The release before this one ranks pending 1,
-- written 2 and every other value 0, and its receipt route passes over a stored written alone.
-- While the two serve side by side, its written report would replace a not_written this release
-- stored and append a comment.written that says written, and its step ranks unconfirmed and
-- not_written below pending. So the database holds the rule for both builds: an update that changes
-- write_receipt must raise its rank, or this trigger refuses it with check_violation and the
-- statement writes nothing. A refused report of the release before rolls back with its event, and
-- the session's next report, which a build of this release answers, reads the receipt as stored.
-- Each move this release makes raises the rank, so the trigger refuses none of its writes, and it
-- fires only where an update changes the value. So it protects a receipt only while a build of the
-- release before writes this table, during a rolling update or after an image rollback to that
-- release; it never refuses a write of this release.
--
-- create trigger takes SHARE ROW EXCLUSIVE on comment_deliveries, which waits for each open write
-- of it, until the migration commits; the migration reads and writes no row. Half a second of
-- lock_timeout, shorter than deadlock_timeout, makes it give up first, having applied nothing, and
-- the runner tries it again (internal/pgmigrate/doc.go).
set local lock_timeout = '500ms';

create function comment_write_receipt_forward() returns trigger language plpgsql as $$
declare
  v_old integer := case old.write_receipt when 'pending' then 1 when 'unconfirmed' then 2
    when 'written' then 3 when 'not_written' then 3 else 0 end;
  v_new integer := case new.write_receipt when 'pending' then 1 when 'unconfirmed' then 2
    when 'written' then 3 when 'not_written' then 3 else 0 end;
begin
  if v_new > v_old then
    return new;
  end if;
  raise exception using errcode = 'check_violation', message = pg_catalog.format(
    'the write receipt of attempt %s of comment %s at %s only goes forward: it is %s, and the update '
    'would make it %s', old.attempt, old.comment_id, old.target, coalesce(old.write_receipt, 'null'),
    coalesce(new.write_receipt, 'null'));
end;
$$;

create trigger comment_write_receipt_forward
  before update of write_receipt on comment_deliveries
  for each row when (old.write_receipt is distinct from new.write_receipt)
  execute function comment_write_receipt_forward();
