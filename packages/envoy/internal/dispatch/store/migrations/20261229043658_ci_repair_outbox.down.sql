-- 20261229043658_ci_repair_outbox.down.sql
--
-- Roll back every process of the release that writes ci_repair_outbox before running this file: a
-- process of that release that stores an answer after the file has run finds no table, and its read
-- fails, so its claim keeps its 30-minute lease and a later pass reads the object again.
--
-- The locks follow the writers' order: the repair key rows first, then the stored answers. The first
-- lock waits for each transaction that is storing an answer, which holds its key row, to commit, and
-- holds off any later one, so the update below sees every row stored. A stored answer that covers its
-- receipt or ends reads of it holds its claim for 24 hours from its store, and the release before
-- this one has no pass that publishes it: the update ends each such claim's lease 30 minutes after
-- its answer was stored at the latest, as that release's own claims end, so a pass of that release
-- reads the object again. Then the file drops the table.
lock table ci_receipt_repairs in exclusive mode;
lock table ci_repair_outbox in access exclusive mode;
update ci_receipt_repairs c
set claim_until = least(c.claim_until, o.stored_at + interval '30 minutes'), answer_stored_at = null,
    updated_at = clock_timestamp()
from ci_repair_outbox o
where (c.raw_stream, c.stream_epoch, c.repo, c.kind, c.object_id, c.context, c.attempt, c.head_key) =
    (o.raw_stream, o.stream_epoch, lower(o.repo), o.kind, o.object_id, o.context, o.attempt, o.head_key)
    and c.claim_gen = o.claim_gen and c.claim_through > 0 and o.effect <> 'none';
drop table ci_repair_outbox;
