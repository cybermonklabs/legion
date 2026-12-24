-- Older builds treat fallback results as ordinary and can remove ci_check on settlement.
-- Keep writes off while a serving build cannot read the column.
-- Before rolling back across this release, follow docs/rollbacks/sections/rolling-back-dispatch-ci-absence-results.md.

alter table check_results
    add column if not exists ci_absent boolean not null default false,
    add column if not exists ci_superseded smallint not null default 0,
    add column if not exists ci_superseding_run_id bigint not null default 0;

-- The unnamed check in the trial used check_results_check1. The separate
-- check_results_check still guards the counts on a passing result.
alter table check_results
    -- squawk-ignore ban-drop-constraint
    drop constraint if exists check_results_check1,
    -- squawk-ignore ban-drop-constraint
    drop constraint if exists check_results_ci_superseded_outcome;
