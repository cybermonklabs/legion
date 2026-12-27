-- pgmigrate:non-transactional
-- The log holds millions of events, and few of them copy a row about a GitHub repository.
create index concurrently if not exists events_without_source_rule
    on public.events (id)
    where type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (source_rule_required is null or words_unread is null);
