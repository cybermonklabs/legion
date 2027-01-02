-- The facts in graph_tuples hold who follows a question, and the view ask_follows reads them there. Dispatch's owner agreed
-- to this deletion: dispatch://INFRA-6722/ask/a3f3a043-6ec0-49f3-979e-ef17e5e32c70
--
-- The table's last foreign key names asks and goes with it.
-- PostgreSQL stops the reads of both tables of a foreign key that goes. asks is seldom free, so each try waits for it
-- alone, half a second at most, and then takes ask_followers at once or not at all: it never waits while it holds a lock
-- that a save wants.
--
-- No .down.sql: nothing brings back what the table held, and a return to the release before needs none.
set local lock_timeout = '500ms';
lock table public.asks in access exclusive mode;
lock table public.ask_followers in access exclusive mode nowait;
-- legion-envoy-vX stopped using ask_followers.
-- squawk-ignore ban-drop-table
drop table public.ask_followers;
drop function public.ask_followers_row_security_stamp();
