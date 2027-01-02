-- Two facts about a server process that each build from the rollback floor on holds to be true, so none reads them. The trigger
-- that wrote them for older builds goes with them.
--
-- Its drop takes ACCESS EXCLUSIVE on server_processes, and the heartbeat of each process waits behind it. At each try the
-- migration first waits half a second at most for that table alone, and then does not wait for the two that go.
--
-- No .down.sql: a release at or above the rollback floor runs without the tables.
set local lock_timeout = '500ms';
lock table public.server_processes in access exclusive mode;
lock table public.server_process_search_upkeep, public.server_process_session_recording in access exclusive mode nowait;
drop trigger server_process_last_facts_kept on public.server_processes;
drop function public.server_process_last_facts_kept();
-- legion-envoy-v@RELEASE@ stopped using server_process_search_upkeep.
-- squawk-ignore ban-drop-table
drop table public.server_process_search_upkeep;
-- legion-envoy-v@RELEASE@ stopped using server_process_session_recording.
-- squawk-ignore ban-drop-table
drop table public.server_process_session_recording;
