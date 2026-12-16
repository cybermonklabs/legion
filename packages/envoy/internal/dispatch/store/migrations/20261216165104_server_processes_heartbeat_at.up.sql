-- pgmigrate:non-transactional
-- server_processes_heartbeat_at on server_processes (heartbeat_at) serves the build announcer's
-- reads of the registry (internal/dispatch/startup): the earliest heartbeat of a live process,
-- which arms its timer, and whether a heartbeat it read live has lapsed since. Each is a range of
-- the index, so a pass reads the rows in its range rather than every row the processes that died
-- without deregistering leave until their prune. The table holds a row a process, so the
-- heartbeat updates the index makes non-HOT, one a process every five seconds, cost nothing that
-- matters.
--
-- It is built concurrently, outside the runner's transaction, as an index on an existing table is
-- (internal/dispatch/store/README.md): the build takes SHARE UPDATE EXCLUSIVE, which no heartbeat,
-- registration or prune waits on. Nothing depends on the index: until it is built, the reads
-- answer the same without it. A build that fails leaves an INVALID index of this name, which the
-- runner drops and builds again at the next attempt.
create index concurrently if not exists server_processes_heartbeat_at
    on server_processes (heartbeat_at);
