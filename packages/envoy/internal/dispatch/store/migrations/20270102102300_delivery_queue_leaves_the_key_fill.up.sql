-- replaces: 20270102102300_delivery_queue_leaves_the_key_fill.up.sql sha256:dc9ca473e28af2f167b54e6b4352a29fc6adbf39d62fe54de58e24dc1853812c
-- 20270102102300_delivery_queue_leaves_the_key_fill.up.sql
--
-- Empty: its change was taken back. The second try follows under INFRA-10517, in new files with new numbers.
-- A database that ran the first text keeps two functions that pass the keys of a comment or a message on to no row of
-- delivery_intents and kept_delivery_expiries. A row gets its keys with its own write, and keeps them. The rows of these two
-- tables in key_fills stay as ended, so no key fill walks them again.
--   select pg_get_functiondef('public.comments_row_security_propagate()'::regprocedure) not like '%delivery_intents%';
-- is true there, and false where the first text did not run.
select 1;
