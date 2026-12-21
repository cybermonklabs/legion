-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.search_text_versions_spec add constraint search_text_versions_spec_project_key_present check (project_key is not null) not valid;
