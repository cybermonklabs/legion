-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. No foreign key names this index until flip slice 4 adds the
-- document tables' keys, so before that it can be dropped on its own.
drop index concurrently if exists artifacts_id_subject_project;
