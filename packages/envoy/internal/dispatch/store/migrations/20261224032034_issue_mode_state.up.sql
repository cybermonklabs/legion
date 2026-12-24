-- Roll back only after replacing Dispatch binaries that serve engine snapshots.
-- Begin the rollback with no issue in a non-default mode state.
--
-- begin;
-- drop table if exists issue_mode_states;
-- delete from schema_migrations where version = 20261224032034;
-- commit;

create table issue_mode_states (
    issue_key text primary key references issues(key) on delete cascade,
    mode_state text not null default 'active'
);
