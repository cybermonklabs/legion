-- The accepted worker wait keeps the digest of its request and its original reply.
set local lock_timeout = '500ms';
lock table public.workflow_task_waits in access exclusive mode nowait;
alter table public.workflow_task_waits
    add column worker_request_digest bytea,
    add column worker_reply bytea,
    add constraint workflow_worker_wait_digest_size check (octet_length(worker_request_digest) = 32) not valid,
    add constraint workflow_worker_wait_reply_pair check ((worker_request_digest is null) = (worker_reply is null)) not valid;
