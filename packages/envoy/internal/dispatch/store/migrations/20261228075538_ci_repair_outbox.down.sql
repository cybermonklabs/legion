-- 20261228075538_ci_repair_outbox.down.sql
--
-- Roll back every process of the release that writes ci_repair_outbox before running this file: a
-- process of that release that stores an answer after the file has run finds no table, and its claim
-- keeps its lease, so its object is read again.
--
-- The lock waits for each transaction that is storing an answer to commit and holds off any later
-- one, so the update below sees every row stored. It then gives each stored answer's claim that is
-- not 'checked' back a lease of its own (lease_through its claimed_through), from the time the answer
-- was stored, so the release before this one, once the lease lapses, keeps the claim where the
-- broker holds its answer and otherwise releases it and reads the object again. The CI intake
-- applied or parked a 'checked' row's message, so its claim stays, as the release before keeps a
-- claim whose answer the broker stored. A claim at 'infinity' with no row stays as well: the release
-- before has no pass that looks for its answer.
-- Then the file drops the table.
--
-- The file keeps its version row, so no boot creates the table again: to serve the release that
-- writes it again, first run the up file by hand (internal/dispatch/store/README.md, "A rollback run
-- by hand is one transaction"). The claims at 'infinity' then have no row, and the passes look for
-- their answers on the notification stream: a claim whose answer the stream no longer holds is
-- released and its object read once more.
lock table ci_repair_outbox in access exclusive mode;
update ci_receipt_debts d set claimed_at = o.stored_at, lease_through = d.claimed_through
from ci_repair_outbox o
where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream, d.claimed_through) =
    (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream, o.claimed_through)
    and d.claimed_at = 'infinity' and o.state <> 'checked';
drop table ci_repair_outbox;
