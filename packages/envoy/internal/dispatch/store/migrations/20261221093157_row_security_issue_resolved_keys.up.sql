-- Validate the keys before the policy uses them.
alter table public.issue_resolved validate constraint issue_resolved_issue_project_fkey;
alter table public.issue_resolved validate constraint issue_resolved_project_key_present;
