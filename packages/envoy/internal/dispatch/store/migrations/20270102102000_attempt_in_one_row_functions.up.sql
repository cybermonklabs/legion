-- replaces: 20270102102000_attempt_in_one_row_functions.up.sql sha256:c4bc5c4e4156b1dbb7db8e73ef5997c87601b9b7fbaf373687044b8b2aae3009
-- 20270102102000_attempt_in_one_row_functions.up.sql
--
-- Empty: its change was taken back. The second try follows under INFRA-10517, in new files with new numbers.
-- A database that ran the first text keeps six functions. No trigger calls one until attempt_in_one_row has run too:
--   select to_regprocedure('public.attempt_to_delivery_intents()');
-- names the function there, and is empty where the first text did not run.
select 1;
