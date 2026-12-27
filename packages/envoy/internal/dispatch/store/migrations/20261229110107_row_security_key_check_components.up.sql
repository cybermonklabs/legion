-- 20261229110107_row_security_key_check_components.up.sql
--
-- Adds the check that a row of components has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."components" add constraint "components_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
