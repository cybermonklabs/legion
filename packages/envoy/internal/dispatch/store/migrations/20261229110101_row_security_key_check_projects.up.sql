-- 20261229110101_row_security_key_check_projects.up.sql
--
-- Adds the check that a row of projects has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."projects" add constraint "projects_row_security_key_check" check ("key" is not null and "key" <> '') not valid;
