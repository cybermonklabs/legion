-- Save the architect attempt and its authority epoch apart from the run epoch.
-- End architect sessions before removing this fence on a rollback.
--
-- begin;
-- alter table issues drop column if exists architect_session_attempt,
--     drop column if exists architect_authority_epoch;
-- delete from schema_migrations where version = 20261224004247;
-- commit;

alter table issues
    add column architect_authority_epoch bigint,
    add column architect_session_attempt uuid;
