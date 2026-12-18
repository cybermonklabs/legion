-- pgmigrate:non-transactional
-- 20261204124954_events_issue_status_marks.up.sql
--
-- Serves metrics.Population.readStatusMarks (legion/metrics/population.go, dispatch://INFRA-7766):
-- reads the status-bearing issue.% events of the scoped issues by (issue_key, created_at, id)
-- without scanning every other event of each issue. The predicate is written with readStatusMarks'
-- own expressions so the planner proves the predicate from the statement under both custom and
-- generic plans.
--
-- Cost on production (measured 2026-12-04 over 2,035,164 events): the predicate matched 208,732
-- status-bearing issue.% events (10% of events), for an expected live index size of about 9 MB.
-- Each insert of a matching event adds one index entry, and the outbox's publish update writes a
-- second entry for the event's new row version until vacuum removes the dead version. One heap
-- pass of events under this predicate took 0.56 s on production; the concurrent build takes two
-- heap passes and a sort of 208,732 entries, expected well under a minute and well inside
-- Dispatch's 30-minute startup probe (infra/gcp/dispatch_kube.go).
--
-- Spec rule 3 exception (INFRA-4847's data rules): this predicate reads payload, which two kinds
-- of event change after insert (`ask.opened` for opened_event_id in events/broker.go, and
-- `artifact.approved` / `artifact.changes_requested` for the approved digest in
-- docs/approval_review.go). No write changes the status key after insert, neither kind is an
-- issue.% event so neither update adds an entry here, and both updates are already not HOT.
--
-- Built concurrently outside the runner's transaction because events is past
-- pgmigrate.CensusTableLimit: the build takes SHARE UPDATE EXCLUSIVE, which holds off no ordinary
-- read or write of events. A failed build leaves an INVALID index of this name, which the runner
-- drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists events_issue_status_marks
    on events (issue_key, created_at, id)
    where type like 'issue.%' and payload->>'status' is not null;
