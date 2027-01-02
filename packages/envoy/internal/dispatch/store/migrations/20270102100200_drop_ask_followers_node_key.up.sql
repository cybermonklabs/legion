-- The facts in graph_tuples hold who follows a question, and the next file drops ask_followers. Dispatch's owner agreed to
-- this deletion: dispatch://INFRA-6722/ask/a3f3a043-6ec0-49f3-979e-ef17e5e32c70
-- This key goes in a file of its own, because one file would have to hold graph_nodes and asks at one moment.
--
-- PostgreSQL stops the reads of both tables of a foreign key that goes. graph_nodes is seldom free, so each try waits for it
-- alone, half a second at most, and then takes ask_followers at once or not at all: it never waits while it holds a lock
-- that a save wants.
set local lock_timeout = '500ms';
lock table public.graph_nodes in access exclusive mode;
lock table public.ask_followers in access exclusive mode nowait;
alter table public.ask_followers
  -- squawk-ignore ban-drop-constraint
  drop constraint ask_followers_node;
