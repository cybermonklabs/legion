-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.handoffs add constraint handoffs_project_key_present check (project_key is not null) not valid;
