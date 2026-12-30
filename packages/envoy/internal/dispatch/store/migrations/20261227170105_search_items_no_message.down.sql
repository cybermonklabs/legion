-- The rollback an operator runs by hand: the drain of the release before this one then writes the row
-- of a message at its next write. This statement queues every message, so that drain writes back the
-- rows that the release pass and the trigger deleted:
--
--   insert into search_items_queue (kind, item_id) select 'message', id::text from messages where issue_key is not null;
drop trigger search_items_no_message on search_items;
drop function search_items_no_message();
