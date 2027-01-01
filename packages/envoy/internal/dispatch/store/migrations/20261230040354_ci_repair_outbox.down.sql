-- Run it once no process of this release serves, and before the down file of
-- 20261230040353_ci_receipt_claim_lease, whose columns it reads. The release before this one keeps a
-- claim for as long as its receipt is kept, so it would never read the object of a claim that no
-- published answer settles. The file frees two forms of these: a claim whose answer only this table
-- holds, and a claim that still has its lease, since its read stored no answer or got a server error.
-- A claim with no claimed_at is one of the release before, whose read can be on its way, and it
-- stays. That release reads only ranges that are not finished, so each finished range that holds a
-- freed claim is ready again from its start. Then the file drops the table.
with freed as (
    update ci_receipt_debts d set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null
    where d.claimed_through > d.answered_through
        and (d.claimed_at < 'infinity' or exists (
            select from ci_repair_outbox o
            where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream, d.claimed_through) =
                (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream, o.claimed_through)))
    returning d.stream_epoch, d.raw_seq
)
update ci_loss_recovery l set phase = 'ready', after_raw = 0, after_receipt = 0, after_guid = ''
where l.phase = 'finished' and exists (
    select from freed f where f.stream_epoch = l.stream_epoch and f.raw_seq between l.first_seq and l.last_seq);
drop table ci_repair_outbox;
delete from schema_migrations where version = 20261230040354;
