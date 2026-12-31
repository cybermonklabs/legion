-- Run by hand outside a transaction. An image rollback can leave this index in place, since it changes
-- no answer. Without it, a reader of the event log from whom a project is hidden reads each hidden
-- event that lies before a full page, which can be tens of thousands for one page. Its migration
-- version stays recorded, so a boot does not rebuild it.
drop index concurrently if exists events_log_project;
