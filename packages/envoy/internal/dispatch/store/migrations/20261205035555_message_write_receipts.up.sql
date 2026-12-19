-- Optional host-write receipts. Legacy accepts retain null metadata and never expire for lack
-- of a receipt their plugin cannot send. write_receipt_expired_at records that Dispatch itself
-- failed an unconfirmed attempt; a later host failure, stored reply or positive receipt clears it.
-- These nullable additions rewrite no row and lock only message_deliveries, ACCESS EXCLUSIVE,
-- for the catalog change. No constraint scans existing rows.
-- The deadline worker uses the persisted due time and the attempt row lock, not a lease.
alter table message_deliveries
  add column write_receipt text,
  add column written_at timestamptz,
  add column write_receipt_due_at timestamptz,
  add column write_receipt_expired_at timestamptz;
alter table message_deliveries add constraint message_write_receipt_valid
  check (write_receipt in ('pending', 'written', 'unconfirmed')) not valid;
