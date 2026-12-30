-- A discarded staging cannot authorize a late check or a later binding.
alter table merge_bot_stagings add column discarded_at timestamptz;
alter table merge_bot_stagings add column discard_reason text;
alter table merge_bot_tree_checks add column revoked_at timestamptz;
alter table merge_bot_tree_checks add column revoked_reason text;
