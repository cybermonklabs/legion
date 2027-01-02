-- 20270101063132_check_run_verdicts_action_required.down.sql: the way back from the migration of the
-- same version. Run 20270101063133's first. A row with the conclusion action_required fails it.
alter table public.check_run_verdicts
    drop constraint check_run_verdicts_conclusion_check,
    add constraint check_run_verdicts_conclusion_check
        check (conclusion in ('success', 'failure'));

delete from schema_migrations where version = 20270101063132;
