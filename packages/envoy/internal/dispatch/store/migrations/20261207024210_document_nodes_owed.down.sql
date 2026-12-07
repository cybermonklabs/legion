-- Run by hand, and only once no process of a build that reads the queue serves: such a build's
-- orphan sweep reads document_nodes_owed and fails on a database without it. No runner applies a
-- rollback script. It drops the trigger first, which takes ACCESS EXCLUSIVE on artifacts for a
-- moment, then the function it runs and the queue. The orphan sweep of a build before this one
-- reads every live document node again, as it did before the queue, and the version stays
-- recorded, so no boot makes the queue again.
drop trigger if exists artifacts_document_nodes_owed on artifacts;
drop function if exists document_nodes_owe();
drop table if exists document_nodes_owed;
