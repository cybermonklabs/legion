-- census: 20261210131614_merge_bot_pending_tree_checks.census.sql
create index merge_bot_tree_checks_pending on merge_bot_tree_checks (repo, reconciled_at nulls first, id)
where reconcile_active and state <> 'done';
