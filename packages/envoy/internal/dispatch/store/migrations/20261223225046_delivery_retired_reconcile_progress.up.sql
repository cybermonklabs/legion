-- The delivery reconcile no longer searches for merged pull requests, lists deploy runs or
-- backfills them, so no step reads the progress these rows record.
delete from delivery_reconcile_progress
where starts_with(step, 'merged_pull_requests/installation/')
  or step in ('runs/deploy', 'runs/deploy/production', 'backfill/runs/deploy', 'backfill/created_at/deploy');
