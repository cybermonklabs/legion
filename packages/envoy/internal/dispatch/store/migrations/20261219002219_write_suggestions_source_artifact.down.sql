-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index: without it a placement's re-key
-- of the suggestions sourced on its files walks write_suggestions.
drop index concurrently if exists write_suggestions_source_artifact;
