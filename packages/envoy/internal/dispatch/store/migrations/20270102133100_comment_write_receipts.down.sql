-- Run by hand, once no process serves a build that reads write_receipt. An image rollback alone leaves
-- the columns and the trigger in place: no older build names the columns, so it never meets the trigger.
-- This drop deletes every stored receipt for good.
drop trigger if exists comment_write_receipt_forward on comment_deliveries;
drop function if exists comment_write_receipt_forward();
alter table comment_deliveries
  drop constraint if exists comment_deliveries_write_receipt_check,
  drop column if exists write_receipt_promised_at,
  drop column if exists write_receipt_at,
  drop column if exists write_receipt;
