-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the Inbox's Agent rows and the unread count of a person's direct conversations then
-- read comments without it.
drop index concurrently if exists comments_direct_roots;
