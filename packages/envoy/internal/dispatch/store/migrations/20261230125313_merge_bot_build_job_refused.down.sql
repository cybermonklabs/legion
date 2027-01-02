-- Restores the journal's kind check without job_refused. The journal is append-only, so the file
-- refuses, and changes nothing, while a job_refused row exists: only such a row fails the check.
--
-- The check comes back validated, as the schema before the up file held it, so the alter table
-- reads the journal once, under the ACCESS EXCLUSIVE lock it takes. A down file runs in one
-- transaction, which holds that lock to its end, so a separate check for job_refused rows under a
-- weaker lock would add a second read of the journal and shorten no wait.
do $$
begin
    alter table merge_bot_build_journal
        drop constraint merge_bot_build_journal_kind_check,
        add constraint merge_bot_build_journal_kind_check check (kind in (
            'job_intent', 'job_created', 'job_create_unknown', 'job_admitted', 'job_worker',
            'pod_seen', 'pod_end', 'job_lost', 'job_deleted', 'refusal', 'result', 'evidence', 'main_intent'
        ));
exception when check_violation then
    raise exception using
        errcode = 'object_not_in_prerequisite_state',
        message = 'job_refused rows exist; nothing changed',
        hint = 'Roll back the image. Leave the journal rows in the database.';
end $$;
