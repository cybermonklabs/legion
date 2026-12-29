-- 20261229052751_comment_write_receipts.up.sql: the receipt a receiving session gives that a
-- person's Send it accepted is saved in its conversation.
--
-- write_receipt is null where no receipt was promised: a take from a host or a plugin that sends
-- none, and every attempt this migration finds. Null means unknown, never written and never not
-- written. A take that promises a receipt writes pending; the accepting session's receipt writes
-- written. write_receipt_at is when the database stored the present value.
--
-- One ALTER TABLE: both columns are nullable with no default, so adding them rewrites no row, and
-- the check is NOT VALID, so no stored row is scanned. It takes ACCESS EXCLUSIVE on
-- comment_deliveries for the catalog change alone. An older build neither reads nor writes the
-- columns, and its inserts leave them null, which the check takes. The triggers that keep
-- message_deliveries beside comment_deliveries (20261227170104_message_bridge) name their columns,
-- so they copy neither column either way.
-- dispatch_reader reads both columns, since neither holds a credential.
alter table comment_deliveries
  add column write_receipt text,
  add column write_receipt_at timestamptz,
  add constraint comment_deliveries_write_receipt_check
    check ((write_receipt is null and write_receipt_at is null) or
           (write_receipt is not null and write_receipt in ('pending', 'written') and
            write_receipt_at is not null and accepted_at is not null)) not valid;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (write_receipt, write_receipt_at) on public.comment_deliveries to dispatch_reader;
end
$$;
