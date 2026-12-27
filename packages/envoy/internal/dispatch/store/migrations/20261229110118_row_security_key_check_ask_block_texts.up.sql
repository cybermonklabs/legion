-- 20261229110118_row_security_key_check_ask_block_texts.up.sql
--
-- Adds the check that a row of ask_block_texts has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."ask_block_texts" add constraint "ask_block_texts_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
