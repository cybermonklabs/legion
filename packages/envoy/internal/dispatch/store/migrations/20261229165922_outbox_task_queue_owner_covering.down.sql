-- Run by hand outside a transaction to remove this performance index.
-- An image rollback does not need its removal; delivery authority and queue membership are unchanged.
drop index concurrently if exists outbox_task_reconciliation_queue_owner_covering;
