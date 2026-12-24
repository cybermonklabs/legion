-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and each former-head probe of the CI repair's view then walks the primary key of
-- pull_request_former_heads again.
drop index concurrently if exists pull_request_former_heads_repo_head;
