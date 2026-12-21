-- Validate the keys before the policy uses them.
alter table public.check_results validate constraint check_results_issue_project_fkey;
alter table public.check_results validate constraint check_results_check_issue_project_fkey;
alter table public.check_results validate constraint check_results_project_key_present;
alter table public.check_results validate constraint check_results_target_project_key_present;
