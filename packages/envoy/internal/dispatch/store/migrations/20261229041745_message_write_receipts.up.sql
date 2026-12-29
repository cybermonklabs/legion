-- 20261229041745_message_write_receipts.up.sql: the receipt a receiving session gives that a
-- person's Send it accepted is saved in its conversation.
--
-- write_receipt is null where no receipt was promised: an accept from a host or a plugin that
-- sends none, and every attempt this migration finds. Null means unknown, never written and never
-- not written. An accept that promises a receipt writes pending; the accepting session's receipt
-- writes written. write_receipt_at is when the database stored the present value.
--
-- One ALTER TABLE: both columns are nullable with no default, so adding them rewrites no row, and
-- the check is NOT VALID, so no stored row is scanned. It takes ACCESS EXCLUSIVE on
-- message_deliveries for the catalog change alone. An older build neither reads nor writes the
-- columns, and its inserts leave them null, which the check takes.
-- dispatch_reader reads both columns, since neither holds a credential.
alter table message_deliveries
  add column write_receipt text,
  add column write_receipt_at timestamptz,
  add constraint message_deliveries_write_receipt_check
    check ((write_receipt is null and write_receipt_at is null) or
           (write_receipt is not null and write_receipt in ('pending', 'written') and
            write_receipt_at is not null and accepted_at is not null)) not valid;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (write_receipt, write_receipt_at) on public.message_deliveries to dispatch_reader;
end
$$;
