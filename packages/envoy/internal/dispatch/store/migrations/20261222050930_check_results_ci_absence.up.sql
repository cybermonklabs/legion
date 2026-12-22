-- Older builds treat fallback results as ordinary and can remove ci_check on settlement.
-- Keep writes off until the configured rollback image understands the column.
-- Before rolling back across this release, follow docs/rollbacks/sections/rolling-back-dispatch-ci-absence-results.md.

set local lock_timeout = '5s';

alter table check_results
    add column ci_absent boolean not null default false,
    add column ci_superseded smallint not null default 0
        check (ci_superseded between 0 and 2 and (ci_superseded = 0 or ci_absent));
