-- Drops merge_bot_person_order_journal (20261213191810), the journal of the order asks the merge bot
-- read to lift the merge window's hold.
-- Rollout: only land mode wrote the table, and production runs the bot off or in print mode until
-- the cutover to land, so the table holds no row and the release before this one never touches it.

-- squawk-ignore ban-drop-table
drop table merge_bot_person_order_journal;
