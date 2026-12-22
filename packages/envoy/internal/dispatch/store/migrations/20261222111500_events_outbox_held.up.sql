-- pgmigrate:non-transactional
-- 20261222111500_events_outbox_held.up.sql
--
-- The index the outbox reads held records through (INFRA-979 plan row 75;
-- internal/dispatch/outbox/batch_read.go, readBatchSQL's held part, and lease.go, nextRetry): the
-- unpublished events no issue, document or project owns whose payload says pending. A held record
-- is a record of a kind an earlier build does not know (model.HeldRecordEventTypes:
-- attestation.recorded), which this release writes with "pending": true so that the outbox of the
-- release before, which reads unpublished events only through events_outbox_fresh,
-- events_outbox_retry and events_outbox_owner (20261101143203_outbox_claim), each of which holds no
-- pending row, never takes one and settles it unsent. This release reads them here, so each goes
-- out once, from a process that knows its kind. The pending subscription commands
-- (api/subscribers.go) belong to an issue or a document, so none is in it.
--
-- The predicate is spelled as readBatchSQL and nextRetry spell theirs, which is what lets Postgres
-- prove it from the query's. It holds only the held records not yet published, a handful at a
-- time, so it stays small however large events grows.
--
-- It is built `concurrently`, outside the runner's transaction, because events is the table every
-- write appends to: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or
-- write waits on. A failed build leaves an INVALID index of this name, which the runner drops with
-- DROP INDEX CONCURRENTLY and builds again on its next attempt or boot. The release before this one
-- reads nothing through it, so the two roll side by side; rolling back past it is an image
-- rollback, and its .down.sql drops it.
create index concurrently if not exists events_outbox_held on events (id)
    where published_at is null and (payload ->> 'pending') = 'true'
      and issue_key is null and artifact_id is null and project_key is null;
