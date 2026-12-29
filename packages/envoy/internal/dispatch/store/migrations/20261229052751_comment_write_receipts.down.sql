-- Run by hand, once no process serves a build that reads write_receipt. An image rollback alone
-- leaves the three columns in place, which no older build reads. This drop deletes every stored
-- receipt for good.
alter table comment_deliveries
  drop constraint if exists comment_deliveries_write_receipt_check,
  drop column if exists write_receipt_promised_at,
  drop column if exists write_receipt_at,
  drop column if exists write_receipt;
