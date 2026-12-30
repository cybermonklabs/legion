-- pgmigrate:non-transactional
-- The log holds millions of events, and few of them copy a row about a GitHub repository.
create index concurrently if not exists events_repository_copy
    on public.events ((case type when 'deploy.written' then payload ->> 'id' when 'deploy.recorded' then payload ->> 'commit' else payload ->> 'number' end))
    where type in ('deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed');
