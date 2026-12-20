-- Drops merge_bot_person_order_journal (20261213191810), the journal of the order asks the merge bot
-- read to lift the merge window's hold. The bot reads no order ask now: a person who wants a held
-- pull request merged moves its issue to the top of the board. No build reads or writes the table.
-- The create migration stays as it was, since a database may have run it (pgmigrate.CheckEdits).
-- Rollout: only land mode wrote the table, and production runs the bot off or in print mode until
-- the cutover to land, so the table holds no row and the release before this one never touches it.

-- squawk-ignore ban-drop-table
drop table merge_bot_person_order_journal;
