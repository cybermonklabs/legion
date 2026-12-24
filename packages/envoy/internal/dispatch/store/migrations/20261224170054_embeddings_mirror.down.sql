-- The rollback an operator runs by hand: a window write of either side no longer reaches its twin,
-- a pending message-side window is no longer parked, and no write takes a moved owner's key. The
-- twins and the parked rows stay; a later write of a parked row's text makes it due again.
drop trigger embeddings_owner_key_delete on embeddings;
drop trigger embeddings_owner_key on embeddings;
drop trigger embeddings_park_message on embeddings;
drop trigger embeddings_mirror on embeddings;
drop function embeddings_owner_key();
drop function embeddings_park_message();
drop function embeddings_mirror();
drop function mirror_window_twin(text, text);
drop function mirror_window_owner(text);
