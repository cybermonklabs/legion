-- pgmigrate:non-transactional
-- 20261229114100_events_pull_request_finalized.up.sql: the index on events through which Dispatch
-- finds the newest pull_request.finalized event of a pull request.
--
-- Each write of a finished pull request's row, and each first or changed default branch of a
-- repository, asks for that event (delivery.finalizedRowsQuery). Without this index the lookup reads
-- all events of the pull request's issue where no such event exists. A default branch asks it for
-- every finished pull request of the repository in one transaction of at most 15 seconds, so a
-- repository with thousands of them never got its default branch recorded.
--
-- The predicate is the lookup's own condition on the type, word for word, so that the planner can
-- prove that the index serves it. The key gives the lookup its order.
--
-- The build is concurrent, since events is large and takes writes all the time. A failed build leaves
-- an INVALID index of this name, which the runner drops and builds again on the next attempt. An
-- event of another type writes no entry.
create index concurrently if not exists events_pull_request_finalized
    on events (issue_key, seq) where type = 'pull_request.finalized';
