-- pgmigrate:non-transactional
-- The log holds millions of events, and few of them copy a row about a GitHub repository.
create index concurrently if not exists events_pull_request_deployed
    on public.events ((payload ->> 'number'), lower(payload ->> 'repo'))
    where type = 'issue.deployed';
