-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.write_suggestions add constraint write_suggestions_project_key_present check (project_key is not null) not valid;
