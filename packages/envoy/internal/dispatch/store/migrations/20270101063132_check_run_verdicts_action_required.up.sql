-- 20270101063132_check_run_verdicts_action_required.up.sql: check_run_verdicts takes each conclusion
-- that merge_window_verdicts takes, so that it can hold the merge window's rows.
set local lock_timeout = '1s';

alter table public.check_run_verdicts
    -- squawk-ignore ban-drop-constraint
    drop constraint check_run_verdicts_conclusion_check,
    add constraint check_run_verdicts_conclusion_check
        check (conclusion in ('success', 'failure', 'action_required')) not valid;
