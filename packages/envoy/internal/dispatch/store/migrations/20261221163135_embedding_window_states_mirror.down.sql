-- The rollback an operator runs by hand: a stamp of either side no longer reaches its twin or
-- removes the twin's dropped windows, and no stamp write takes a moved owner's key.
drop trigger embedding_window_states_owner_key_delete on embedding_window_states;
drop trigger embedding_window_states_owner_key on embedding_window_states;
drop trigger embedding_window_states_mirror on embedding_window_states;
drop function embedding_window_states_owner_key();
drop function embedding_window_states_mirror();
