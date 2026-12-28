-- pgmigrate:non-transactional
-- 20261228083452_events_comment_receipts.up.sql: the index on events through which a read at a
-- cut finds the receipts of a mention's delivery attempts, built concurrently.
--
-- Why it exists. A read at a cut looks up the newest comment.delivery event of each attempt of a
-- mention at or before the cut (internal/dispatch/asof, commentDeliveriesShadow), and finds it by
-- the comment's id, which that event's payload holds under comment_id. No other
-- index of events is keyed by it: through the owner's index the read took every event of the
-- comment's issue once for each attempt. On a generated database of 1.04 million events, the
-- comments of an issue of 4,561 comments, 1,245 attempts and 61,298 events took over 30 s at a
-- cut, and 0.57 s with this index. The index was 3.3 MB there, for 46,065 receipts.
--
-- The key is the comment's id, then the event's id newest first. The predicate is the read's own
-- list of types word for word (asof.CommentReceiptTypes), so that the planner can prove that the
-- index serves the read. asof.TestEachEventIndexNamesTheTypesItsShadowReads compares the two.
--
-- What it costs. The insert of a comment.delivery event writes one entry, about 100 bytes of WAL
-- and 10 microseconds, and so does each update by which the outbox publishes the event or puts off
-- its next try. No update in place can hold those: published_at and next_attempt_at are in other
-- indexes. No other event writes one.
--
-- A concurrent build takes SHARE UPDATE EXCLUSIVE, which holds off no ordinary read or write of
-- events. It reads the table two times and waits for each older snapshot. A failed build leaves an
-- INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again
-- on the next attempt.
create index concurrently if not exists events_comment_receipts
    on events ((payload ->> 'comment_id'), id desc)
    where type in ('comment.delivery');
