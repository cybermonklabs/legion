-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.priority_members add constraint priority_members_project_key_present check (project_key is not null) not valid;
