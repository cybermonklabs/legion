-- pgmigrate:non-transactional
-- 20261231092300_events_log_project.up.sql: the index on events through which the event log
-- (GET /api/v1/events/log, GET /api/v2/events) passes the events that its reader may not see
-- (core.EventsPastHiddenSQL).
--
-- The log answers in the order of the ids and tests each event against its reader's access. Without
-- this index a reader reads each hidden event that lies before a full page, one by one: tens of
-- thousands where a private project wrote them in one run. With it the read asks for the next event
-- of each project that the reader sees, and goes on from the nearest one.
--
-- The first column is the project that decides who reads the event, and '' where the row does not hold
-- that project for good: a document can move, a person's mark follows its agent, and a priority's
-- change is for everyone. The read tests the events of '' one by one. subject_project is no such key:
-- a child's event holds the child's project there, and an event keeps it when its document moves.
-- The read writes the expression as it is here (core.EventLogProjectSQL), or the planner cannot use
-- the index.
--
-- The build is concurrent, since events is large and takes writes all the time. A failed build leaves
-- an INVALID index of this name, which the runner drops and builds again on the next attempt. The read
-- uses the index only while it is valid, and until then reads each hidden event.
create index concurrently if not exists events_log_project
    on events ((coalesce(case
        when type in ('priority.updated', 'user_agent_state.updated') then null
        when type in ('step.recorded', 'plan.recorded') then split_part(coalesce(issue_key, payload->>'issue'), '-', 1)
        else coalesce(project_key, split_part(issue_key, '-', 1)) end, '')), id);
