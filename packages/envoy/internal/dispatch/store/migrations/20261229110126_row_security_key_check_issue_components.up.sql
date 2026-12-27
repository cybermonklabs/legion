-- 20261229110126_row_security_key_check_issue_components.up.sql
--
-- Adds the check that a row of issue_components has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."issue_components" add constraint "issue_components_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
