-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the list of a session's direct posts then reads comments without it.
drop index concurrently if exists comments_direct_session_created;
