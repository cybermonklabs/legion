-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the catch-up pass then reads a person's published events through another index or a
-- scan of events.
drop index concurrently if exists events_person_words_published;
