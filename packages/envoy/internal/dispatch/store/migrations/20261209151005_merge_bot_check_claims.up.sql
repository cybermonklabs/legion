-- census: 20261209151005_merge_bot_check_claims.census.sql
alter table merge_bot_tree_checks
    add column claimant uuid,
    add column number int not null default 0,
    add column check_runs jsonb not null default '[]',
    add column reconcile_active boolean not null default true,
    add column reconciled_at timestamptz;

create index merge_bot_tree_checks_reconcile on merge_bot_tree_checks (repo, reconciled_at nulls first, id)
where reconcile_active and state not in ('binding', 'post_intended', 'post_sending');
