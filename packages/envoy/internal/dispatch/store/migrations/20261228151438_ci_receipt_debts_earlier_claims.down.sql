-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the loss pass then reads every claimed receipt row for a claim to take back.
drop index concurrently if exists ci_receipt_debts_earlier_claims;
