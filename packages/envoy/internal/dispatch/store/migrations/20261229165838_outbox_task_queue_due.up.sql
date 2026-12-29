-- pgmigrate:non-transactional
-- Fresh and due task claims need a schedule-keyed range after completed targets leave sparse
-- index pages: a fresh-only index has no leading condition to bound that physical history.
-- Cover the owner exclusion without reading the heap. The non-unique concurrent build permits
-- ordinary reads and writes, can wait for older snapshots, and is retried by the runner on failure.
create index concurrently if not exists outbox_task_reconciliation_queue_due
    on outbox_task_reconciliation_queue (next_attempt_at, id) include (owner);
