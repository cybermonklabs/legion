-- Validate the keys before the policy uses them.
alter table public.search_text_versions_spec validate constraint search_text_versions_spec_project_key_present;
