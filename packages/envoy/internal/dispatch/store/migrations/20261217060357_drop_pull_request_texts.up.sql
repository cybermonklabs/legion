-- 20261217060357_drop_pull_request_texts.up.sql
--
-- No release reads or writes pull_request_texts: no statement of the server names the table, and
-- no function of the schema writes it. The only writes the table can take are the cascades of its
-- foreign key, on a delete or a re-key of a pull_request_heads row, and they write nothing to a
-- table with no row. So the release before this one serves beside this migration unchanged, the
-- drop needs no earlier release that stops reading the table (cmd/dispatch/README.md, "Database
-- migrations"), and rolling back past it is an image rollback alone, to any release.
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
--   attribution_database_refusal()
--                        the guard: 20261130131125 calls it once, through a function it drops in
--                        the same migration, to refuse a database whose encoding or collation
--                        the attribution reading could not trust, and nothing has called it since.
--                        That migration still runs it on every database that applies it, since it
--                        makes the function itself; only the copy left behind afterwards goes.
--
-- No `if exists`: 20261130131125, 20261130131127 and 20261216193502 make each of these
-- unconditionally and no later migration drops one, so every database at the version before this
-- one holds them, and `if exists` would pass over a schema that is not the one this migration was
-- written for.
--
-- Squawk's ban-drop-table and ban-drop-function guard a client that still calls what a migration
-- drops. No release calls any of these: the table's trigger is the one caller of
-- pull_request_texts_keys(), which is the one caller of attribution_keys(…) and, through
-- attribution_reading(), of that function's catalog lookup; the two wrappers are called by the
-- table's own policies alone; attribution_database_refusal() has no caller left; and no Go
-- statement names the table or a function of it.
-- TestMigrationDropsThePullRequestTextsAndWhatOnlyTheyUsed reads the catalog, before the drop, for
-- anything else that refers to a dropped function.
--
-- Locks: the migration first takes ACCESS EXCLUSIVE on pull_request_heads and then on
-- pull_request_texts, the order a head write that deletes or re-keys a head row takes them in (the
-- row, then the cascade into the texts). The drop alone would lock pull_request_texts first and
-- pull_request_heads second, as it removes the foreign key's action triggers there, and a head
-- write in flight would then close a deadlock cycle with it, which the runner does not retry. It
-- reads no row, so it holds both for the catalog write alone. While its request for
-- pull_request_heads waits for a reader or writer in flight, every later statement on that table
-- queues behind it, the release before's among them where two builds serve at once; lock_timeout
-- bounds that wait, and so the stall each attempt can give them, to 500 ms, and the runner then
-- pauses and tries again within its three-minute budget (pgmigrate.LockTimeoutRetryBudget). A boot
-- whose budget runs out exits, and the next start tries again while the older processes go on
-- serving. pull_request_heads is not among the tables that long reads hold
-- (store.TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation, which holds this
-- migration to exactly those two locks). The function drops lock no table.
set local lock_timeout = '500ms';

lock table public.pull_request_heads, public.pull_request_texts in access exclusive mode;
lock table public.delivery_pull_requests in share row exclusive mode;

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

-- squawk-ignore ban-drop-function
drop function public.attribution_database_refusal();
