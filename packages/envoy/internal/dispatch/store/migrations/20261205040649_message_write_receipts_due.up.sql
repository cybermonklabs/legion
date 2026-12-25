-- pgmigrate:non-transactional
-- The deadline worker reads only unresolved accepts. This concurrent partial index blocks no
-- ordinary reader or writer and rewrites no row. Legacy deliveries have no deadline. A failed
-- attempt without write_receipt_expired_at is a host failure, which is settled; one with it is
-- Dispatch's own expiry. The predicate is api's messageDeliverySettledSQL, negated.
create index concurrently if not exists message_write_receipts_due
  on message_deliveries (write_receipt_due_at, message_id, attempt)
  where write_receipt_due_at is not null and write_receipt = 'pending'
    and reply_id is null and withdrawn_at is null
    and not (state = 'failed' and write_receipt_expired_at is null);
