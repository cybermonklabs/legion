-- The release before this one never reads the two tables, so their rows mean nothing to it.
drop table ci_repair_turns;
drop table ci_repair_passes;
delete from schema_migrations where version = 20261230052500;
