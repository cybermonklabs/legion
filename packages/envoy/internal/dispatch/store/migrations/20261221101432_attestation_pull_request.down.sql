alter table workflow_nodes drop constraint if exists workflow_nodes_attestation_pull_request;
delete from schema_migrations where version = 20261221101432;
