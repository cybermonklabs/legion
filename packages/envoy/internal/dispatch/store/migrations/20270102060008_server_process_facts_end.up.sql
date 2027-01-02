-- 20270102060008_server_process_facts_end.up.sql: a process that registers, ends or is pruned writes server_processes alone.
--
-- The trigger server_process_facts_kept kept six tables for the releases that asked them what each process can do. No
-- release at or above the rollback floor asks them, and the next six files drop them, one each.
--
-- server_processes_legion_fence_activation calls a function that lets each registration pass since 20270101033000, so the
-- trigger and its function go too. The two columns stand in a few databases alone, from an earlier text of two migrations.
--
-- Each statement takes ACCESS EXCLUSIVE on server_processes, for a catalog-only change. The heartbeat of each process waits
-- behind it for half a second at most, and the runner tries again after a refusal.
--
-- No .down.sql: no release at or above the rollback floor needs the triggers or the columns.
set local lock_timeout = '500ms';

drop trigger server_process_facts_kept on public.server_processes;
-- squawk-ignore ban-drop-function
drop function public.server_process_facts_kept();
drop trigger server_processes_legion_fence_activation on public.server_processes;
-- squawk-ignore ban-drop-function
drop function public.legion_fence_activation();

alter table public.server_processes
  -- The release of cybermonklabs/legion#20148 stopped using server_processes.keyword_spec_vectors.
  -- squawk-ignore ban-drop-column
  drop column if exists keyword_spec_vectors,
  -- The release of cybermonklabs/legion#20148 stopped using server_processes.excerpts_owed_by_document.
  -- squawk-ignore ban-drop-column
  drop column if exists excerpts_owed_by_document;
