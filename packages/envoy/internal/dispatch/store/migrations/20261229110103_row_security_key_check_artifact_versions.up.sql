-- 20261229110103_row_security_key_check_artifact_versions.up.sql
--
-- Adds the check that a row of artifact_versions has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."artifact_versions" add constraint "artifact_versions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
