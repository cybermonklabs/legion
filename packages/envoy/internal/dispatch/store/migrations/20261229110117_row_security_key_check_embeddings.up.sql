-- 20261229110117_row_security_key_check_embeddings.up.sql
--
-- Adds the check that a row of embeddings has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."embeddings" add constraint "embeddings_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
