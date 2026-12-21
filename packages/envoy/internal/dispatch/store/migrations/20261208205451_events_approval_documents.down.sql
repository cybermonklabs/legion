-- Run by hand outside a transaction. An image rollback can leave this additive
-- performance index in place. Removing it changes no historical answer, but
-- candidate selection can scan the event log until the index is rebuilt.
-- Its migration version stays recorded, so a boot does not rebuild it.
drop index concurrently if exists events_approval_documents;
