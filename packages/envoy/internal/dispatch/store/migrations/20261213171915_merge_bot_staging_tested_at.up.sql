-- The passing verdict may precede the end of landing. Its database time binds
-- queue snapshots to the result without treating a running staging as proof.
alter table merge_bot_stagings add column tested_at timestamptz;
