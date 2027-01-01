-- Run by hand, outside a transaction. A rollback of the image can leave this index in place, since it
-- refuses no write. PostgreSQL refuses to drop it while a foreign key names both of its columns, so
-- drop such a foreign key first.
drop index concurrently if exists issues_project_and_key;
