-- Run by hand, once no process serves a build that writes unconfirmed or not_written, and after
-- clearing those values: the narrower check is not valid, so it holds back new writes of them but
-- not stored rows.
alter table comment_deliveries
  -- squawk-ignore ban-drop-constraint
  drop constraint comment_deliveries_write_receipt_check,
  add constraint comment_deliveries_write_receipt_check
    check ((write_receipt is null and write_receipt_at is null and write_receipt_promised_at is null) or
           (write_receipt is not null and write_receipt in ('pending', 'written') and
            write_receipt_at is not null and accepted_at is not null and
            (write_receipt_promised_at is null or write_receipt_promised_at <= write_receipt_at))) not valid;
