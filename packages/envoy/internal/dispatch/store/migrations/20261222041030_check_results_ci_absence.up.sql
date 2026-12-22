-- Older builds treat fallback results as ordinary and can remove ci_check on settlement.
-- Keep writes off until the configured rollback image understands the column.
-- Before rolling back across this release, follow docs/rollbacks/sections/rolling-back-dispatch-ci-absence-results.md.

set local lock_timeout = '5s';

alter table check_results add column ci_absent boolean not null default false;
