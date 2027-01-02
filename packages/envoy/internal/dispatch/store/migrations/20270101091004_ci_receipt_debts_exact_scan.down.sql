-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the loss pass then reads the rows through ci_receipt_debts_loss_scan or the table.
drop index concurrently if exists ci_receipt_debts_exact_scan;
