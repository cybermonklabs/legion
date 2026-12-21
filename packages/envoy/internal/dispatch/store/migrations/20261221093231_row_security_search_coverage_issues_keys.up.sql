-- Validate the keys before the policy uses them.
alter table public.search_coverage_issues validate constraint search_coverage_issues_project_key_present;
