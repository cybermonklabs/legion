-- 20261229110104_row_security_key_check_artifacts.up.sql
--
-- Adds the check that a row of artifacts has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."artifacts" add constraint "artifacts_row_security_key_check" check (num_nonnulls("subject_project", owner) = 1 and ("subject_project" is null or ("subject_project" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
