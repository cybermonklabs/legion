-- 20261217063009_role_holders_mirror_key_updates.up.sql — role_holders_mirror ignores an update of
-- issue_role_holders that changes its key alone.
--
-- role_holders_mirror fires after every insert, update and delete on issue_role_holders and upserts
-- the pair into issue_role_session_holders, setting its claim to '' and works_step to false
-- (20261203183106). store.FillKeys keys the rows stored before 20261217062959 with an update that
-- writes project_key alone, and that update would fire it on every row it keys, wiping each session
-- holder's claim. So the update arm becomes a trigger of its own whose WHEN skips an update that
-- changes project_key and nothing else: it fires where project_key is as it was, as it fired before
-- on every update, a no-op update included, or where any column the release before writes moved.
-- Inserts and deletes fire as they did. The change lives in the database, so the release before,
-- which still serves beside this one in a roll, shares it.
--
-- Both statements are in this one transaction, so no update falls between the two triggers. Each
-- takes SHARE ROW EXCLUSIVE on issue_role_holders, which holds off its writes and no read, for the
-- catalog write alone, and reads no row. It rewrites and refuses no row. Rollback is an image
-- rollback, and the triggers stay.
create or replace trigger role_holders_mirror after insert or delete on public.issue_role_holders
	for each row execute function public.role_holders_mirror();
create trigger role_holders_mirror_update after update on public.issue_role_holders
	for each row when (old.project_key is not distinct from new.project_key
		or (old.issue_key, old.role, old.session, old.recorded_at, old.daemon_proven)
			is distinct from (new.issue_key, new.role, new.session, new.recorded_at, new.daemon_proven))
	execute function public.role_holders_mirror();
