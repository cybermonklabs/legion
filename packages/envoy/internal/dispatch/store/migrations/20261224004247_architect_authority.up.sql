-- The grant carries its run so a stop can retire it without changing authority history.
-- End architect sessions before removing this fence on a rollback.
--
-- begin;
-- drop table if exists issue_architect_authority;
-- delete from schema_migrations where version = 20261224004247;
-- commit;

create table issue_architect_authority (
    issue_key text primary key references issues(key) on delete cascade,
    run_epoch bigint not null,
    authority_epoch bigint not null,
    session_attempt uuid not null
);
