-- Drops the record of the stacks that the merge bot's landings made. A build that reads it then fails
-- each landing that makes a stack, so run this only once no process serves such a build. The next boot
-- of a release with 20270101170858 makes the table again, empty, so this file deletes that row.
drop table merge_bot_landing_stacks;
delete from schema_migrations where version = 20270101170858;
