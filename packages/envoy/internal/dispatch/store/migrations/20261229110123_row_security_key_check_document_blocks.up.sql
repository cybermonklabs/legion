-- 20261229110123_row_security_key_check_document_blocks.up.sql
--
-- Adds the check that a row of document_blocks has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."document_blocks" add constraint "document_blocks_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
