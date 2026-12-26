-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the /api/v2 issue list's cut of inherited advances then finds its cut roots from the
-- parent key index.
drop index concurrently if exists issues_cross_parents;
