-- replaces: 20270102062301_drop_decision_keeps.up.sql sha256:41132c70faaadf732966642b93c1b1fb8006fb936d18f13d73434e5717c85763
-- Emptied before it ran in production. A database that ran the first text has no table decision_keeps:
--   select to_regclass('public.decision_keeps');
-- The second try of this deletion follows under INFRA-10514, in new files.
select 1;
