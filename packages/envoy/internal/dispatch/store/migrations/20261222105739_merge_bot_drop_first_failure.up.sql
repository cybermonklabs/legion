-- The merge bot no longer reads or writes the retry timestamp. Stop any older Dispatch
-- process that still uses the column before applying this migration.
-- squawk-ignore ban-drop-column
alter table merge_bot_stagings drop column first_failure;
