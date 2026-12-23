-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index: without it the re-reads of
-- write suggestion targets walk write_suggestions.
drop index concurrently if exists write_suggestions_suggested;
