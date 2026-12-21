-- Validate the keys before the policy uses them.
alter table public.write_suggestions validate constraint write_suggestions_project_key_present;
