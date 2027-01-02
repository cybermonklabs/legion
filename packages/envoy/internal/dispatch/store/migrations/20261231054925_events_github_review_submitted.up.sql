-- pgmigrate:non-transactional
create unique index concurrently if not exists events_github_review_submitted on events
    ((payload ->> 'repository_id'), (payload ->> 'pull_id'), (payload ->> 'review_id'))
    where type = 'issue.github_review_submitted';
