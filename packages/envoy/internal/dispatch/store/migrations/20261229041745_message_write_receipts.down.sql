-- Run by hand, once no process serves a build that reads write_receipt. An image rollback alone
-- leaves both columns in place, which no older build reads. This drop deletes every stored
-- receipt for good.
alter table message_deliveries
  drop constraint if exists message_deliveries_write_receipt_check,
  drop column if exists write_receipt_at,
  drop column if exists write_receipt;
