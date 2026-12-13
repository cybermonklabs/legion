-- Run by hand outside a transaction, before rolling back past 20261212195306. Nothing of the release
-- before reads the index. Without it, an insert or a delete of an issue reads workflow_nodes whole to find the nodes whose copied project it sets.
drop index concurrently if exists workflow_nodes_issue;
