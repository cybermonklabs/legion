-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Drop verification_issue_dependents first
-- (20270102130001_verification_dependents.down.sql); its merge-target arm then reads no index.
drop index concurrently if exists pull_request_heads_merged_into;
