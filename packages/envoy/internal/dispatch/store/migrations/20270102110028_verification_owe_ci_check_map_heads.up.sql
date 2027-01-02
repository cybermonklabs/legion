-- 20270102110028_verification_owe_ci_check_map_heads.up.sql
--
-- A repository's CI checks map that comes, changes or retires marks owed to the verification writer
-- each issue with an open pull request of the repository: the writer reads the map that the
-- repository's head row names. A new read of the same map marks nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on ci_check_map_heads alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_ci_check_map_heads_insert after insert on ci_check_map_heads
  for each row when (new.map_id is not null) execute function verification_owe_on_ci_check_map_heads();
create trigger verification_owe_ci_check_map_heads_update after update on ci_check_map_heads
  for each row when ((old.repo, old.map_id) is distinct from (new.repo, new.map_id))
  execute function verification_owe_on_ci_check_map_heads();
create trigger verification_owe_ci_check_map_heads_delete after delete on ci_check_map_heads
  for each row when (old.map_id is not null) execute function verification_owe_on_ci_check_map_heads();
