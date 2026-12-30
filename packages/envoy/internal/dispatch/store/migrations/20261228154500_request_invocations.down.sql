-- Drops the tables of invocations, and every invocation's record with them. The next boot of a
-- release with 20261228154500 makes them again, so this file deletes that row. It deletes the row
-- of 20261230101500_dispatch_reader_replay_key_copies too: 20261228154500 grants the read role the
-- keys and digests of both tables, that migration takes them back and can run again, and while its
-- row stays, dispatch_reader could read them.
-- A release that has 20261228154500 and not 20261230101500 makes the tables with those columns
-- readable to dispatch_reader, until a release that has both migrates.
drop table request_invocation_steps;
drop table request_invocations;
delete from schema_migrations where version in (20261228154500, 20261230101500);
