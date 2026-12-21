-- Validate the keys before the policy uses them.
alter table public.handoffs validate constraint handoffs_issue_project_fkey;
alter table public.handoffs validate constraint handoffs_project_key_present;
