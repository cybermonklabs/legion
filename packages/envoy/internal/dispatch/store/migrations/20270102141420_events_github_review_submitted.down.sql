-- pgmigrate:non-transactional
drop index concurrently if exists events_github_review_submitted;
