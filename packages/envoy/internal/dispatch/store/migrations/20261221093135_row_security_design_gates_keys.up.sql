-- Validate the keys before the policy uses them.
alter table public.design_gates validate constraint design_gates_issue_project_fkey;
alter table public.design_gates validate constraint design_gates_project_key_present;
