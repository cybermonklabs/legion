-- Drops the record of the stacks that the merge bot made. A build that reads it then fails each record
-- and each read of a stack, so run this only once no process serves such a build. The next boot of a
-- release with 20270101161734 makes the table again, empty, so this file deletes that row.
drop table merge_bot_stack_conversions;
delete from schema_migrations where version = 20270101161734;
