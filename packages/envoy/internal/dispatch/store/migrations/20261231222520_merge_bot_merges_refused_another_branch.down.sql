-- Restores the merge journal's refusal kind check without merged_into_another_branch. The file
-- refuses, and changes nothing, while a row of that kind exists: only such a row fails the check.
--
-- The check comes back validated, as the schema before the up file held it, so the alter table
-- reads the journal once, under the ACCESS EXCLUSIVE lock it takes. A down file runs in one
-- transaction, which holds that lock to its end, so a separate check for such rows under a weaker
-- lock would add a second read of the journal and shorten no wait.
do $$
begin
    alter table merge_bot_merges
        drop constraint merge_bot_merges_refused_kind_check,
        add constraint merge_bot_merges_refused_kind_check check (refused_kind in (
            '', 'github_refused', 'stack_merge_failed', 'merged_outside_landing'
        ));
exception when check_violation then
    raise exception using
        errcode = 'object_not_in_prerequisite_state',
        message = 'merged_into_another_branch rows exist; nothing changed',
        hint = 'Roll back the image. Leave the journal rows in the database.';
end $$;
