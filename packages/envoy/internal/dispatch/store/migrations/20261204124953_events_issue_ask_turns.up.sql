-- pgmigrate:non-transactional
-- replaces: 20261204124953_events_issue_ask_turns.up.sql sha256:47d6f5a9080ab4979daf2752d8758d157b2306eb53e70319874f9b704d9b1e80
-- replaces: 20261204124953_events_issue_ask_turns.up.sql sha256:7b79dcde60c990f3f324acd5d8c07677c18e4437c7b509954f612be0411d8067
-- Serves metrics.Population.readAskTurns (legion/metrics/population.go, dispatch://INFRA-7766):
-- reads the ask-turn events of the scoped issues by (issue_key, created_at, id) without scanning
-- every other event of each issue.
create index concurrently if not exists events_issue_ask_turns
    on events (issue_key, created_at, id)
    where type in ('ask.opened', 'ask.handed_back', 'ask.answered', 'ask.resolved');
