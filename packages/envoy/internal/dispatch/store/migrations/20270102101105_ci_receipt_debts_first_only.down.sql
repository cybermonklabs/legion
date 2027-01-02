-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the covered-gap rule then reads the rows through the table.
drop index concurrently if exists ci_receipt_debts_first_only;
