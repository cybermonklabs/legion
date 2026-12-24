-- Roll back only after replacing Dispatch binaries that serve engine snapshots.
-- Begin the rollback with no issue in a non-default mode state.
--
-- begin;
-- alter table issues drop column if exists mode_state;
-- delete from schema_migrations where version = 20261224032034;
-- commit;

alter table issues add column mode_state text not null default 'active';
