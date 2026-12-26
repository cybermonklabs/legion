-- pgmigrate:non-transactional
-- The log holds millions of events, and few of them copy a row about a GitHub repository.
create index concurrently if not exists events_deploy_written
    on public.events ((payload ->> 'id'))
    where type = 'deploy.written';
