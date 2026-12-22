-- Run by hand: drops the CI record of check runs and the CI-lane intake's own tables, with every
-- row they hold. Only a build at or after this migration reads or writes them, so roll the image
-- back first; the next start of such a build rebuilds nothing from the stream that left it, and
-- the backfill (envoy-dispatch ci-backfill) reads the open heads again.
drop table ci_event_held;
drop table ci_event_gaps;
drop table ci_event_parked;
drop table ci_event_projections;
drop table ci_event_positions;
drop table ci_check_runs;
