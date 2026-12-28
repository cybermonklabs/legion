-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index; without it the loss scan and the
-- finish read scan the epoch's receipt rows.
drop index concurrently if exists ci_receipt_debts_open;
