-- The CodeGraph push hand-off records the after commit and GitHub's push time of the last push
-- event of a source's default branch, for the scheduler's lag and alerts only: a push wakes the
-- role, and no run target or gate reads them (ruling 213).
alter table codegraph_sources
    add column pushed_commit text,
    add column pushed_at timestamptz;
