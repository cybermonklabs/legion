-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and a page of one project's issues in the one board order then sorts the ties of each rank
-- again through issues_project_rank.
drop index concurrently if exists issues_project_rank_order;
