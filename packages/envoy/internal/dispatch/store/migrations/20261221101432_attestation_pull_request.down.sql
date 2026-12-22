-- The named attestations stay, as nodes of kind pull_request_attestation, which the earlier build
-- does not read; the next roll forward lists them again.
--
-- Run it with `psql -v ON_ERROR_STOP=1 --single-transaction -f <file>`: the 5 s `lock_timeout` then
-- bounds its wait for workflow_nodes' ACCESS EXCLUSIVE lock, so the reads and writes of workflow
-- records do not queue behind it for longer than that; a wait past 5 s fails it, changing nothing,
-- and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table workflow_nodes drop constraint if exists workflow_nodes_attestation_pull_request;
delete from schema_migrations where version = 20261221101432;
