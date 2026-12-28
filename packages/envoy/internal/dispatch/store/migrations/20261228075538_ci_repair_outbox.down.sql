-- Gives each stored answer's claim back its lease, from the time the answer was stored, so the
-- release before this one, once the lease lapses, keeps the claim where the broker holds its answer
-- and otherwise releases it and reads the object again; then drops the table.
update ci_receipt_debts d set claimed_at = o.stored_at
from ci_repair_outbox o
where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream, d.claimed_through) =
    (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream, o.claimed_through)
    and d.claimed_at = 'infinity';
drop table ci_repair_outbox;
