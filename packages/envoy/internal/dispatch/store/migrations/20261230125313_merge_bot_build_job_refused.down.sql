-- Restores the journal's kind check without job_refused. The journal is append-only, so the file
-- refuses, and changes nothing, while a job_refused row exists.
do $$
begin
    lock table merge_bot_build_journal in access exclusive mode;
    if exists (select 1 from merge_bot_build_journal where kind = 'job_refused') then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = 'job_refused rows exist; nothing changed',
            hint = 'Roll back the image. Leave the journal rows in the database.';
    end if;
    alter table merge_bot_build_journal
        drop constraint merge_bot_build_journal_kind_check,
        add constraint merge_bot_build_journal_kind_check check (kind in (
            'job_intent', 'job_created', 'job_create_unknown', 'job_admitted', 'job_worker',
            'pod_seen', 'pod_end', 'job_lost', 'job_deleted', 'refusal', 'result', 'evidence', 'main_intent'
        ));
end $$;
