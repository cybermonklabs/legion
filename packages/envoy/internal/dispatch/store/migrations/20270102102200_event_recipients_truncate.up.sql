-- replaces: 20270102102200_event_recipients_truncate.up.sql sha256:0aa7c5e41a09c50394597442cf3ab5ec94766eba16ebf5d7775f19ebf9ec679d
-- 20270102102200_event_recipients_truncate.up.sql
--
-- Empty: its change was taken back. The second try follows under INFRA-10517, in new files with new numbers.
-- A database that ran the first text keeps a function that leaves event_recipients_catch_up alone at a truncate of events:
--   select pg_get_functiondef('public.event_recipients_truncated()'::regprocedure) not like '%event_recipients_catch_up%';
-- is true there, and false where the first text did not run.
select 1;
