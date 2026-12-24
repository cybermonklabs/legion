alter table merge_bot_tree_checks add column refs_deleted_at timestamptz;

-- squawk-ignore require-concurrent-index-creation
create index merge_bot_tree_checks_refs_to_delete on merge_bot_tree_checks (repo, id)
    where ci_sends > 0 and refs_deleted_at is null and (state = 'done' or not reconcile_active);
