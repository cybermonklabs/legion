-- 20261230233511_merge_window_current_lists_owed_moves.down.sql
--
-- Restores merge_window_current_file_lists without the owed moves and deletes the version row, so
-- the next upgrade replaces the view again. A branch whose force push is parked then keeps its
-- lists current until the repair pass marks the move.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the view's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
create or replace view public.merge_window_current_file_lists with (security_invoker = on) as
select f.repo, f.number, f.head_sha, f.base_ref, f.files, f.unread
from public.pull_request_window_files f
left join public.merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
where p.invalidated_at is null or f.read_at > p.invalidated_at;
delete from public.schema_migrations where version = 20261230233511;
