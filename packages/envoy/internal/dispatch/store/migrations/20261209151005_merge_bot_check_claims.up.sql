-- census: 20261209151005_merge_bot_check_claims.census.sql
-- replaces: 20261209151005_merge_bot_check_claims.up.sql sha256:746be507f6eb260a613cdadb76b72f6fa25a3e7bb2ac70f1878761d7b6dbee1c
-- Add check-post claimant identities, all observed check ids, and an indexed
-- reconciliation cursor for duplicate or interrupted check and CI writes.
-- Rollout: expand only bot tree-check state. Defaults keep older writers valid,
-- and older readers ignore the added columns. Apply before land activation;
-- production remains off/print until cutover approval.
alter table merge_bot_tree_checks
    add column claimant uuid,
    add column number int not null default 0,
    add column check_runs jsonb not null default '[]',
    add column reconcile_active boolean not null default true,
    add column reconciled_at timestamptz;

create index merge_bot_tree_checks_reconcile on merge_bot_tree_checks (repo, reconciled_at nulls first, id)
where reconcile_active and state not in ('binding', 'post_intended', 'post_sending');
