-- 20261229110108_row_security_key_check_messages.up.sql
--
-- Adds the check that a row of messages has all of its keys. NOT VALID reads no stored row: the server
-- validates the check once it runs. This locks no other existing table.
set local lock_timeout = '500ms';

alter table public."messages" add constraint "messages_row_security_key_check" check (((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) and (coalesce(author ->> 'kind', '') <> 'system' or coalesce(author ->> 'id', '') <> 'dispatch-outbox' or (undelivered_role is not null and undelivered_event_ids is not null))) not valid;
