-- 20261231210713_merge_bot_build_parts_held.up.sql: the build-service tester journals parts_held
-- when a run starts to hold part Jobs back because its running part Jobs fill max_running_parts,
-- with the count, the cap and the parts left, which GET /api/v2/merge-bot/staging shows.
--
-- The kind check is replaced in one statement, as 20261230125313_merge_bot_build_job_refused.up.sql
-- replaces it: drop without cascade and add check not valid are catalog-only, and the check it
-- replaces is narrower than the new one, so every stored row satisfies the new one and no later
-- validation is needed. merge_bot_build_journal is no held relation: each statement on it is a short
-- append or a read of one run.
alter table merge_bot_build_journal
    -- squawk-ignore ban-drop-constraint
    drop constraint merge_bot_build_journal_kind_check,
    add constraint merge_bot_build_journal_kind_check check (kind in (
        'job_intent', 'job_created', 'job_create_unknown', 'job_admitted', 'job_worker',
        'pod_seen', 'pod_end', 'job_lost', 'job_refused', 'job_deleted', 'refusal', 'result', 'evidence', 'main_intent',
        'parts_held'
    )) not valid;
