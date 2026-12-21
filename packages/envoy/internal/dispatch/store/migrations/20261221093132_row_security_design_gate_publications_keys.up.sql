-- Validate the keys before the policy uses them.
alter table public.design_gate_publications validate constraint design_gate_publications_issue_project_fkey;
alter table public.design_gate_publications validate constraint design_gate_publications_project_key_present;
