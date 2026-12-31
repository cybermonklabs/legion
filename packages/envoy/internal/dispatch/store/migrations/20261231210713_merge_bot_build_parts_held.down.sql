-- Restores the journal's kind check without parts_held. The journal is append-only, so the file
-- refuses, and changes nothing, while a parts_held row exists.
--
-- The check comes back not valid, as the schema before the up file held it, so the alter table reads
-- no row and cannot find a parts_held row itself. It runs first, and takes the ACCESS EXCLUSIVE lock
-- that a down file's one transaction holds to its end, so no parts_held row can be added between
-- the read for one and the new check. The read then refuses, and the raise rolls the alter back.
do $$
begin
    alter table merge_bot_build_journal
        drop constraint merge_bot_build_journal_kind_check,
        add constraint merge_bot_build_journal_kind_check check (kind in (
            'job_intent', 'job_created', 'job_create_unknown', 'job_admitted', 'job_worker',
            'pod_seen', 'pod_end', 'job_lost', 'job_refused', 'job_deleted', 'refusal', 'result', 'evidence', 'main_intent'
        )) not valid;
    if exists (select 1 from merge_bot_build_journal where kind = 'parts_held') then
        raise exception using
            errcode = 'object_not_in_prerequisite_state',
            message = 'parts_held rows exist; nothing changed',
            hint = 'Roll back the image. Leave the journal rows in the database.';
    end if;
end $$;
