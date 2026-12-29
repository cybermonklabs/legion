-- pgmigrate:non-transactional
-- Cover the task half of an owner's ordered publisher window so sparse heap pages left by
-- completed targets do not make a primary-key walk through unrelated owners cheaper.
-- This non-unique concurrent build permits ordinary reads and writes, can wait for older
-- snapshots, and is retried by the runner on failure.
create index concurrently if not exists outbox_task_reconciliation_queue_owner_covering
    on outbox_task_reconciliation_queue (owner, id) include (next_attempt_at);
