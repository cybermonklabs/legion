-- Drops what the merge bot's queue route wrote, which its direct landing replaced: the queue
-- journal merge_bot_queue_actions (20261213174558), the journal of foreign queue removals
-- merge_bot_foreign_dequeues (20261217000531), and the merge-group tree check's
-- refs_deleted_at with its index (20261217083607). The bot now lands each tested unit itself, with
-- no merge queue, and journals it in merge_bot_merges (the next migration). No build reads or writes
-- what this drops. The three migrations stay as they were, since a database may have run them
-- (pgmigrate.CheckEdits).
-- Rollout: only land and drain wrote these, and no release ran the bot in either mode; production
-- keeps it off or in print mode until the owner's cutover, so the tables hold no row.

-- squawk-ignore ban-drop-table
drop table merge_bot_queue_actions;

-- squawk-ignore ban-drop-table
drop table merge_bot_foreign_dequeues;

-- merge_bot_tree_checks holds no row in production (above), so the drop waits on no reader.
-- squawk-ignore require-concurrent-index-deletion
drop index merge_bot_tree_checks_refs_to_delete;

-- squawk-ignore ban-drop-column
alter table merge_bot_tree_checks drop column refs_deleted_at;
