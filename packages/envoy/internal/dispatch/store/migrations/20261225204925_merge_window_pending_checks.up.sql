-- An in-progress GitHub check has no conclusion. The journal stores it as an empty string.
-- Widening the constraint admits every row the previous release wrote. The replacement does
-- not scan historical rows, which already satisfied the narrower constraint.
alter table merge_window_verdicts
    -- squawk-ignore ban-drop-constraint
    drop constraint merge_window_verdicts_conclusion_check,
    add constraint merge_window_verdicts_conclusion_check
        check (conclusion in ('', 'success', 'failure')) not valid;
