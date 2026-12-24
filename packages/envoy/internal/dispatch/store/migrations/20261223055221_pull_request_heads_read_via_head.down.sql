-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Drop check_states_owe_commit first
-- (20261223055229_check_states_owe_commit.down.sql); its arm for a parent's pull request then reads
-- no index.
drop index concurrently if exists pull_request_heads_read_via_head;
