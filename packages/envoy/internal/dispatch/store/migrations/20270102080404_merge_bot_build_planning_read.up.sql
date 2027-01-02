-- 20270102080404_merge_bot_build_planning_read.up.sql: the build-service tester journals
-- planning_read_refused at the first refused read of a held run's plan Job's or inventory Job's
-- objects since their last good read, and planning_read_answered at a good read after it, each with
-- the Job's role, so every process counts the refused reads that lose the run from the same time.
--
-- The kind check is replaced in one statement, as 20261231210713_merge_bot_build_parts_held.up.sql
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
        'parts_held', 'planning_read_refused', 'planning_read_answered'
    )) not valid;
