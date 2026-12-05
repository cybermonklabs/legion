-- pgmigrate:non-transactional
-- The deadline worker reads only unresolved accepts. This concurrent partial index blocks no
-- ordinary reader or writer and rewrites no row. Legacy deliveries have no deadline.
create index concurrently if not exists message_write_receipts_due
  on message_deliveries (write_receipt_due_at, message_id, attempt)
  where write_receipt_due_at is not null and write_receipt = 'pending'
    and reply_id is null and withdrawn_at is null
    and not (state = 'failed' and error is distinct from 'Not delivered: the session ended without confirming a transcript write or storing a reply. It may still receive this message if it resumes.');
