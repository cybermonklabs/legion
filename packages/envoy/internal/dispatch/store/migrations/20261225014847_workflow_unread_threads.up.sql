-- pgmigrate:non-transactional
-- Read the issue's still-unread threads without walking a person's other issues.
create index concurrently if not exists user_threads_workflow_unread on user_threads (issue_key, login, thread_id)
where issue_key is not null and unread and dismissed_at is null;
