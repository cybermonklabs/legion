-- 20261229110127_row_security_key_check_issue_links.up.sql
--
-- Adds the check that a row of issue_links has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."issue_links" add constraint "issue_links_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_key" is not null and target_owner_required is not null and target_parties is not null) not valid;
