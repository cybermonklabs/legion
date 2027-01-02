-- pgmigrate:non-transactional
-- 20270102122000_events_step_record.up.sql
--
-- The index behind the read of the newest step.recorded of one run: one search, however many events the
-- log has.
--
-- On a database whose events is larger than the run builds in place, the run records the build as owed,
-- and the background job of a process whose roles include `worker` builds it once the process serves
-- (store/background-index-builds.md). Until then such a read scans the log, and its answer is the same.
--
-- It is built `concurrently`, outside the runner's transaction, because nearly every write appends to
-- events: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on.
create index concurrently if not exists events_step_record
    on public.events ((payload ->> 'id'), id) where type = 'step.recorded';
