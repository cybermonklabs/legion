-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.check_state_serials add constraint check_state_serials_project_key_present check (project_key is not null) not valid;
