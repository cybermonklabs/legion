-- replaces: 20261231222520_merge_bot_merges_refused_another_branch.up.sql sha256:d0e7c5c45dd1cba404b808b126ba2bcb02ae7602efb8aa13c9c0ff3b83a07e4c
-- A database that ran the first text has the same check: the two texts differ in the header alone.
--
-- 20261231222520_merge_bot_merges_refused_another_branch.up.sql: the merge journal
-- (merge_bot_merges) records a pull request that merged into another branch than the landing's, or
-- into one the bot could not read, with a refusal kind of its own, merged_into_another_branch, in
-- place of merged_outside_landing. The main failure record reads merged_outside_landing as a squash
-- on the landing's branch (mergebotstore/main_failure_records.go), and a squash in another branch
-- is none.
--
-- A row an earlier release refused keeps its kind. The release before this one never writes the new
-- kind and reads a row of it as a refused merge that is none of the bot's, as it reads its own, so
-- it rolls beside this one (internal/dispatch/store/README.md, "Rolling releases"). Rolling back
-- needs only the image.
--
-- The kind check is replaced in one statement, as 20261230125313_merge_bot_build_job_refused.up.sql
-- replaces its: drop without cascade and add check not valid are catalog-only, and the check it
-- replaces is narrower than the new one, so every stored row satisfies the new one and no later
-- validation is needed. merge_bot_merges is no held relation: each statement on it reads or writes
-- the few rows of one landing.
alter table merge_bot_merges
    -- squawk-ignore ban-drop-constraint
    drop constraint merge_bot_merges_refused_kind_check,
    add constraint merge_bot_merges_refused_kind_check check (refused_kind in (
        '', 'github_refused', 'stack_merge_failed', 'merged_outside_landing', 'merged_into_another_branch'
    )) not valid;
