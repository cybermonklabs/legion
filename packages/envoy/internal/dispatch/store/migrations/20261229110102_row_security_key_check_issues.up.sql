-- 20261229110102_row_security_key_check_issues.up.sql
--
-- Adds the check that a row of issues has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."issues" add constraint "issues_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
