-- The rollback an operator runs by hand: a comment with no issue and no document may owe windows
-- again.
drop trigger comment_block_state_owner on comment_block_state;
drop function comment_block_state_owner();
delete from public.schema_migrations where version = 20261230200031;
