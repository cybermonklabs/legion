-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and a page of the one board order across every project then sorts every issue again.
drop index concurrently if exists issues_rank_order;
