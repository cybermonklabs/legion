-- 20261228075538_ci_repair_outbox.down.sql
--
-- Roll back every process of the release that writes ci_repair_outbox before running this file: a
-- process of that release that stores an answer after the file has run finds no table, and its claim
-- keeps its lease, so its object is read again.
--
-- The lock waits for each transaction that is storing an answer to commit and holds off any later
-- one, so the update below sees every row stored. It then gives each stored answer's claim that is
-- not 'checked' back its lease, from the time the answer was stored, so the release before this one,
-- once the lease lapses, keeps the claim where the broker holds its answer and otherwise releases it
-- and reads the object again; a 'checked' row's answer reached the CI intake or the stream, so its
-- claim stays, as the release before keeps a claim whose answer the broker stored. Then it drops the
-- table.
lock table ci_repair_outbox in access exclusive mode;
update ci_receipt_debts d set claimed_at = o.stored_at
from ci_repair_outbox o
where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream, d.claimed_through) =
    (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream, o.claimed_through)
    and d.claimed_at = 'infinity' and o.state <> 'checked';
drop table ci_repair_outbox;
