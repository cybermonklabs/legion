-- pgmigrate:non-transactional
-- The deadline worker reads only unresolved accepts. This concurrent partial index blocks no
-- ordinary reader or writer and rewrites no row. Legacy deliveries have no deadline.
create index concurrently if not exists message_write_receipts_due
  on message_deliveries (write_receipt_due_at, message_id, attempt)
  where write_receipt_due_at is not null;
