-- Run it once no process of this release serves. It releases the claim of each stored answer that no
-- applied answer covers: the release before this one keeps a claim for as long as its receipt is
-- kept, so it would never read that object, whose answer only this table may hold. Then it drops the
-- table.
update ci_receipt_debts d set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null
from ci_repair_outbox o
where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream, d.claimed_through) =
    (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream, o.claimed_through)
    and d.claimed_through > d.answered_through;
drop table ci_repair_outbox;
delete from schema_migrations where version = 20261230040354;
