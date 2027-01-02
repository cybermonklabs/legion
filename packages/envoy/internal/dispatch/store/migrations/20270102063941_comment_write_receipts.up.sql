-- 20270102063941_comment_write_receipts.up.sql: the receipt a receiving session gives that a person's
-- Send it took is saved in its conversation, or not.
--
-- write_receipt is null where no receipt was promised or given: a take from a host or a plugin that
-- sends none, and every attempt this migration finds. Null means unknown, never written and never not
-- written. A take that promises a receipt writes pending. The taking session's receipt writes written,
-- the row is saved in its conversation, or not_written, its own word that the row is not there.
-- Dispatch writes unconfirmed where the session is gone and never answered its promise, so nothing says
-- whether the row was saved. write_receipt_at is when the database stored the present value, and
-- write_receipt_promised_at when it stored pending, which no later value overwrites: a read of an
-- earlier moment would otherwise answer unknown for an attempt that stood pending then.
--
-- The three columns are nullable with no default, so adding them rewrites no row, and the check is
-- NOT VALID, so no stored row is scanned. The release before this one names none of the columns, so it
-- serves on this schema, and each attempt it writes holds null in all three, which the check takes. The
-- triggers that keep message_deliveries beside comment_deliveries name their columns, so they copy
-- none of these. dispatch_reader reads all three, since none holds a credential.
--
-- A receipt only goes forward: null < pending < unconfirmed < written = not_written
-- (model.WriteReceiptStepSQL), so a later written or not_written replaces unconfirmed, and nothing
-- replaces written or not_written. Every write of this release raises the rank. The trigger holds the
-- same rule for every other writer of the column: an update that changes write_receipt without raising
-- its rank is refused with check_violation and writes nothing. It fires only where an update names the
-- column and changes its value, so a write that leaves the receipt alone, as every write of the release
-- before does, never meets it.
--
-- The statements take ACCESS EXCLUSIVE on comment_deliveries until commit, and every read and write of
-- comment_deliveries waits behind them. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within its
-- retry budget (pgmigrate.RetryLockTimeouts). Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

alter table comment_deliveries
  add column write_receipt text,
  add column write_receipt_at timestamptz,
  add column write_receipt_promised_at timestamptz,
  add constraint comment_deliveries_write_receipt_check
    check ((write_receipt is null and write_receipt_at is null and write_receipt_promised_at is null) or
           (write_receipt is not null and write_receipt in ('pending', 'unconfirmed', 'written', 'not_written') and
            write_receipt_at is not null and accepted_at is not null and
            (write_receipt_promised_at is null or write_receipt_promised_at <= write_receipt_at))) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (write_receipt, write_receipt_at, write_receipt_promised_at) on public.comment_deliveries to dispatch_reader;
  end if;
end
$$;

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
