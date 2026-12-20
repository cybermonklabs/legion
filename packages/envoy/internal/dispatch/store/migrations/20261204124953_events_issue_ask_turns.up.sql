-- pgmigrate:non-transactional
-- 20261204124953_events_issue_ask_turns.up.sql
--
-- Serves metrics.Population.readAskTurns (legion/metrics/population.go, dispatch://INFRA-7766):
-- reads the ask-turn events of the scoped issues by (issue_key, created_at, id) without scanning
-- every other event of each issue.
--
-- The predicate writes metrics.askTurnEventTypes in its own order as literals: the planner uses a
-- partial index only when it can prove the read's condition implies the predicate, which it cannot
-- prove from `type = any($2)` under a generic plan.
--
-- Cost on production (measured 2026-12-04 over 2,035,164 events): the predicate matched 28,608
-- ask-turn events (1.4% of events), for an expected live index size of about 1.5 MB. Each insert
-- of an ask-turn event adds one index entry, and the outbox's publish update writes a second entry
-- for the event's new row version until vacuum removes the dead version. One heap pass of events
-- under this predicate took 0.42 s on production; the concurrent build takes two heap passes and a
-- sort of 28,608 entries, expected well under a minute and well inside Dispatch's 30-minute
-- startup probe (infra/gcp/dispatch_kube.go).
--
-- Built concurrently outside the runner's transaction.
-- The build takes SHARE UPDATE EXCLUSIVE, which holds off no ordinary
-- read or write of events. A failed build leaves an INVALID index of this name, which the runner
-- drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
-- replaces: 20261204124953_events_issue_ask_turns.up.sql sha256:47d6f5a9080ab4979daf2752d8758d157b2306eb53e70319874f9b704d9b1e80
create index concurrently if not exists events_issue_ask_turns
    on events (issue_key, created_at, id)
    where type in ('ask.opened', 'ask.handed_back', 'ask.answered', 'ask.resolved');
