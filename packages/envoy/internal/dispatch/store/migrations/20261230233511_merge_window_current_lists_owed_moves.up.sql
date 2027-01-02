-- 20261230233511_merge_window_current_lists_owed_moves.up.sql
--
-- A branch that owes a move, a row of merge_window_base_moves_owed that a parked push event wrote
-- and the repair pass has not marked yet, has no current file list. A force push parked that way
-- would otherwise leave the lists read before it current until the repair, and they would judge
-- the code owners of a branch that no longer holds their commits. The repair deletes the row in the
-- transaction that marks the move, so from then on the lists the move leaves current count again.
--
-- The view keeps its columns, their order, their types and their grants, so the release before
-- reads it as before, and from then on leaves out the same lists. Create or replace resets the
-- view's options, so this restates security_invoker. The replacement holds
-- merge_window_current_file_lists ACCESS EXCLUSIVE for its catalog write, and its wait for that
-- lock stops at 3 s, so the view's reads queue behind it no longer than that. Rollback is the image
-- alone: the release before reads the view's columns only.

set local lock_timeout = '3s';
create or replace view merge_window_current_file_lists with (security_invoker = on) as
select f.repo, f.number, f.head_sha, f.base_ref, f.files, f.unread
from pull_request_window_files f
left join merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
where (p.invalidated_at is null or f.read_at > p.invalidated_at)
  and not exists (select from merge_window_base_moves_owed o where o.repo = f.repo and o.base_ref = f.base_ref);
