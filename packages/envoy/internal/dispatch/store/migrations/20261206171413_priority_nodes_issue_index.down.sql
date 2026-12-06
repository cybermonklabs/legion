-- Run by hand outside a transaction, before rolling back past 20261206171413. Nothing of the release
-- before reads the index. No statement reads it.
drop index concurrently if exists priority_nodes_issue;
