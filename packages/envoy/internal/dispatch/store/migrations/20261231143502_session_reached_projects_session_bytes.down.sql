-- Run by hand, outside a transaction. A rollback of the image can leave this index in place: it is not
-- unique, so it refuses no write.
drop index concurrently if exists session_reached_projects_session_bytes;
