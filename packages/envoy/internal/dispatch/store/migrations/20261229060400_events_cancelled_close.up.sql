-- pgmigrate:non-transactional
-- 20261229060400_events_cancelled_close.up.sql: the index on events through which the issue list
-- finds the issues that were closed as cancelled, built concurrently.
--
-- Why it exists. Each issue of the list answers the sequence of its last close when that close was
-- a cancellation (cancelled_close_seq). A list of every issue is read in blocks of up to 4,000 keys,
-- and a block asks for all of its cancelled closes at once (issueFactCancelledClose,
-- internal/dispatch/api/issue_block.go). No other index tells a cancelled close from another one:
-- through events_issue_state the read took the event of each done issue from the heap.
--
-- The predicate is the read's own condition word for word, so that the planner can prove that the
-- index serves the read. It holds an entry for each cancelled close alone, so it stays small beside
-- events.
--
-- What it costs. Only the insert of a cancelled close writes an entry, and so does each update by
-- which the outbox publishes that event or puts off its next try.
--
-- A concurrent build takes SHARE UPDATE EXCLUSIVE, which holds off no ordinary read or write of
-- events. It reads the table two times and waits for each older snapshot. A failed build leaves an
-- INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again
-- on the next attempt.
create index concurrently if not exists events_cancelled_close
    on events (issue_key, seq)
    where type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled';
