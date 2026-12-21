-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.embedding_issue_sources add constraint embedding_issue_sources_project_key_present check (project_key is not null) not valid;
