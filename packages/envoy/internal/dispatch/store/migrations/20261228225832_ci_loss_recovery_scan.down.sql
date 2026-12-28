-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index; without it the pass sorts the
-- ranges it reads.
drop index concurrently if exists ci_loss_recovery_scan;
