-- pgmigrate:non-transactional
-- The priorities read lists open work under no live priority in update-time order. This index
-- holds only the open issues in model.IssueStatusesInFlight, so that read need not scan issues.
create index concurrently if not exists issues_open_in_flight on public.issues (updated_at desc, key)
  include (project_key) where closed_at is null and status in ('in_progress', 'testing', 'needs_review', 'retro');
