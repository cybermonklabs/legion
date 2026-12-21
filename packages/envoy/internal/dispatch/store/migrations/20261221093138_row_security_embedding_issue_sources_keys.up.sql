-- Validate the keys before the policy uses them.
alter table public.embedding_issue_sources validate constraint embedding_issue_sources_project_key_present;
