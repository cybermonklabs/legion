-- 20261217060357_drop_pull_request_texts.up.sql
--
-- Drops pull_request_texts (20261130131125), the functions of its key trigger
-- (20261130131127_attribution_reading), and the two row-security wrappers that only its policies
-- call (20261216193502_viewer_functions, 20261216193756_row_security_pull_request_texts).
--
-- No release reads or writes pull_request_texts: no statement of the server names the table, and
-- no trigger or function of the schema writes it. So the release before this one serves beside
-- this migration unchanged, the drop needs no earlier release that stops reading the table
-- (cmd/dispatch/README.md, "Database migrations"), and rolling back past it is an image rollback
-- alone, to any release.
--
-- The statements, in the order the catalog's dependencies need:
--
--   pull_request_texts   with the table go its indexes (pull_request_texts_keys,
--                        pull_request_texts_reading, pull_request_texts_messages_not_read), its
--                        trigger pull_request_texts_keys, its three policies, its foreign key to
--                        pull_request_heads and the action triggers that key put on
--                        pull_request_heads.
--   pull_request_texts_keys()
--                        the trigger's function, which no other trigger calls.
--   attribution_reading()
--                        reads pull_request_texts_keys() from the catalog by its name, so each
--                        call fails once that function is gone; nothing else calls it.
--   attribution_keys(…)  called by pull_request_texts_keys() alone.
--   dispatch_rule_pull_request_texts(…), dispatch_limited_rule_pull_request_texts(…)
--                        called by the table's viewer and limited_reader policies alone, and
--                        dropped after the table, since each policy depends on its wrapper.
--
-- No `if exists`: 20261130131125, 20261130131127 and 20261216193502 make each of these
-- unconditionally, so every database at the version before this one holds them, and `if exists`
-- would pass over a schema that is not the one this migration was written for.
--
-- Squawk's ban-drop-table and ban-drop-function guard a client that still calls what a migration
-- drops. No release calls any of these: the table's trigger is the one caller of
-- pull_request_texts_keys(), which is the one caller of attribution_keys(…) and, through
-- attribution_reading(), of that function's catalog lookup; the two wrappers are called by the
-- table's own policies alone; and no Go statement names the table or a function of it.
--
-- Locks: the drop takes ACCESS EXCLUSIVE on pull_request_texts and on pull_request_heads, whose
-- foreign-key triggers it removes. It reads no row, so it holds both for the catalog write alone,
-- each wait bounded by pgmigrate.LockTimeout and tried again within the run's budget.
-- pull_request_heads is not among the tables that long reads hold
-- (store.TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation, which holds this
-- migration to exactly those two locks). The function drops lock no table.
-- squawk-ignore ban-drop-table
drop table public.pull_request_texts;

-- squawk-ignore ban-drop-function
drop function public.pull_request_texts_keys();

-- squawk-ignore ban-drop-function
drop function public.attribution_reading();

-- squawk-ignore ban-drop-function
drop function public.attribution_keys(text, text, text, text, text[]);

-- squawk-ignore ban-drop-function
drop function public.dispatch_rule_pull_request_texts(text, integer);

-- squawk-ignore ban-drop-function
drop function public.dispatch_limited_rule_pull_request_texts(text, integer);
