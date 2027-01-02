-- pgmigrate:non-transactional
-- 20270102021635_events_owed_issue_architect_only.up.sql
--
-- The index behind the outbox claim's architect check (outbox.architectFactReady): the events that are owed to the issue's
-- architect alone, owed_keys = array['issue-architect']. The claim asks it for each outstanding event it weighs, so an event owed to
-- anyone else costs a probe that finds no entry and reads no row of events, and the save of any other event pays for the condition
-- alone.
--
-- Until the background job has built it (store/background-index-builds.md) the claim reads each event it weighs by events_pkey and
-- checks owed_keys on the row. A concurrent build waits for no ordinary read or write.
create index concurrently if not exists events_owed_issue_architect_only
    on public.events (id)
    where owed_keys = array['issue-architect'];
