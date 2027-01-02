-- Keep the registered worker's key with the session. Existing launches and
-- reservations without a session keep NULL.
set local lock_timeout = '500ms';
lock table workflow_run_launches in access exclusive mode nowait;
alter table workflow_run_launches
    add column worker_key_thumbprint text,
    add constraint workflow_launch_worker_key_shape
        check (worker_key_thumbprint is null or (session <> '' and worker_key_thumbprint ~ '^[A-Za-z0-9_-]{43}$')) not valid;
