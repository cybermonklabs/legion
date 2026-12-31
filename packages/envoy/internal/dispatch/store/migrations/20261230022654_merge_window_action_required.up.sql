alter table merge_window_verdicts
    -- squawk-ignore ban-drop-constraint
    drop constraint merge_window_verdicts_conclusion_check,
    add constraint merge_window_verdicts_conclusion_check
        check (conclusion in ('success', 'failure', 'action_required')) not valid;
