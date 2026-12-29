-- 20261229093000_comment_write_receipts_settled.up.sql: two more values of a Send's write receipt.
--
-- not_written is the taking session's own report that the post's row is not in its conversation,
-- the one evidence of that Dispatch can have. unconfirmed is Dispatch's: the session is gone and
-- its promise was never answered, so nothing says whether the row was saved. A later written or
-- not_written replaces unconfirmed; nothing replaces written or not_written
-- (model.WriteReceiptStepSQL).
--
-- The check is replaced in one statement, as 20261227192552_ci_event_parked_lock_conflict.up.sql
-- replaces its: drop without cascade and add check not valid are catalog-only, and the check it
-- replaces is narrower, so every stored row satisfies the new one and no later validation is
-- needed. It keeps every clause of 20261229052751 over write_receipt_promised_at and adds the two
-- values alone. It takes ACCESS EXCLUSIVE on comment_deliveries for the catalog change alone. The
-- release before this one writes only pending and written, which both checks take.
alter table comment_deliveries
  -- squawk-ignore ban-drop-constraint
  drop constraint comment_deliveries_write_receipt_check,
  add constraint comment_deliveries_write_receipt_check
    check ((write_receipt is null and write_receipt_at is null and write_receipt_promised_at is null) or
           (write_receipt is not null and write_receipt in ('pending', 'unconfirmed', 'written', 'not_written') and
            write_receipt_at is not null and accepted_at is not null and
            (write_receipt_promised_at is null or write_receipt_promised_at <= write_receipt_at))) not valid;
