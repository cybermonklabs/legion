-- Run by hand outside a transaction if this performance index must be removed.
-- An image rollback needs no schema change; the index grants no additional delivery authority.
drop index concurrently if exists events_outbox_task_reconciliation_due;
