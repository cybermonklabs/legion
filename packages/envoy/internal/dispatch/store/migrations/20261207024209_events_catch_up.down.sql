-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own. The decisions step's catch-up then reads every event of its window again, as it did before
-- the index, so a process's first catch-up reads every event of the log, and its version stays
-- recorded, so no boot builds it again.
drop index concurrently if exists events_catch_up;
