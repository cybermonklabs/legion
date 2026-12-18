-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and legion.SessionProjects then reads legion_current's claim-session rows by a scan.
drop index concurrently if exists legion_current_claim_session;
