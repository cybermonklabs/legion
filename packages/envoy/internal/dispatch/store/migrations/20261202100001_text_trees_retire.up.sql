-- 20261202100001_text_trees_retire.up.sql
-- text_trees caches display trees that readers can build again from the markdown. Replace it
-- with an empty table under the same name and with the same columns. The release before still
-- works: its reads name columns, and its insert uses ON CONFLICT DO NOTHING without a target.
-- After this commits, no build reads the retired relation.
--
-- The rename locks the table alone, so an autovacuum of its TOAST relation does not block it.
-- The runner's first lock waits for an autovacuum of the table itself. The 500 ms lock_timeout
-- bounds how long the rename waits for readers and writers, and how long they queue behind it.
--
-- The primary key leads with version for version retention, replacing text_trees_version. Name
-- the constraint because the retired table still holds text_trees_pkey until the next migration
-- drops it; otherwise Postgres names the new one text_trees_pkey1. The preceding migration kept
-- the finished text_tree_rebuild cursors, so the release before does not repeat a finished fill
-- during the rollout or after a rollback.
set local lock_timeout = '500ms';
alter table text_trees rename to text_trees_retired;
create table text_trees (
    sum bytea not null,
    mode smallint not null,
    version integer not null,
    tree bytea not null,
    created_at timestamptz not null default now(),
    constraint text_trees_version_mode_sum primary key (version, mode, sum)
);
