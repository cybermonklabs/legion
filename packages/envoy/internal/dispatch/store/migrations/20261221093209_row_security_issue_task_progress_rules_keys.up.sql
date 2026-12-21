-- Validate the keys before the policy uses them.
alter table public.issue_task_progress_rules validate constraint issue_task_progress_rules_project_key_present;
