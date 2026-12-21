-- The named attestations stay, as nodes of kind pull_request_attestation, which the earlier build
-- does not read; the next roll forward lists them again.
alter table workflow_nodes drop constraint if exists workflow_nodes_attestation_pull_request;
delete from schema_migrations where version = 20261221101432;
