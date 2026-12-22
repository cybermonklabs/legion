-- pgmigrate:non-transactional
-- Cover the visibility and owner predicates while reading a dismissal page in cursor order.
-- Build without blocking mark writes and keep the original index for the rolling release.
create index concurrently if not exists user_threads_dismissed_covering
    on user_threads (login, dismissed_at desc, thread_id desc)
    include (project_key, issue_key, artifact_id) where dismissed_at is not null;
