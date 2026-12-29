-- 20261229034207_message_write_receipts_settled.up.sql: two more values of a Send's write receipt.
--
-- not_written is the accepting session's own report that the message's row is not in its
-- conversation. unconfirmed is Dispatch's: the session is gone and its promise was never answered,
-- so nothing says whether the row was saved. A later written or not_written replaces unconfirmed;
-- nothing replaces written or not_written (model.WriteReceiptStepSQL).
--
-- The check is replaced in one statement, as 20261227192552_ci_event_parked_lock_conflict.up.sql
-- replaces its: drop without cascade and add check not valid are catalog-only, and the check it
-- replaces is narrower, so every stored row satisfies the new one and no later validation is
-- needed. It takes ACCESS EXCLUSIVE on message_deliveries for the catalog change alone. The
-- release before this one writes only pending and written, which both checks take.
alter table message_deliveries
  -- squawk-ignore ban-drop-constraint
  drop constraint message_deliveries_write_receipt_check,
  add constraint message_deliveries_write_receipt_check
    check ((write_receipt is null and write_receipt_at is null) or
           (write_receipt is not null and write_receipt in ('pending', 'unconfirmed', 'written', 'not_written') and
            write_receipt_at is not null and accepted_at is not null)) not valid;
