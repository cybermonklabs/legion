-- The standing report uniqueness index still serves the earlier release.
drop index concurrently if exists public.workflow_run_reports_standing_launch;
