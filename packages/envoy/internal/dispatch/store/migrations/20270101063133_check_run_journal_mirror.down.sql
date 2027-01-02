-- 20270101063133_check_run_journal_mirror.down.sql: the way back from the migration of the same
-- version. Run it once no process serves a build that writes check_run_verdicts for the merge window.
-- The merge_window_* pair holds every value, so the copies go. It waits for no lock: where a process
-- still uses one of the tables, it fails and changes nothing, and you run it again.
lock table public.merge_window_verdicts, public.merge_window_post_attempts,
  public.check_run_verdicts, public.check_run_post_attempts in access exclusive mode nowait;

drop trigger merge_window_verdicts_journal_lock on public.merge_window_verdicts;
drop trigger merge_window_verdicts_mirror on public.merge_window_verdicts;
drop trigger merge_window_post_attempts_journal_lock on public.merge_window_post_attempts;
drop trigger merge_window_post_attempts_number on public.merge_window_post_attempts;
drop trigger merge_window_post_attempts_mirror on public.merge_window_post_attempts;
drop trigger check_run_verdicts_journal_lock on public.check_run_verdicts;
drop trigger check_run_verdicts_mirror on public.check_run_verdicts;
drop trigger check_run_post_attempts_journal_lock on public.check_run_post_attempts;
drop trigger check_run_post_attempts_mirror on public.check_run_post_attempts;
drop function public.check_run_journal_lock();
drop function public.merge_window_post_attempts_number();
drop function public.merge_window_verdicts_mirror();
drop function public.check_run_verdicts_mirror();
drop function public.merge_window_post_attempts_mirror();
drop function public.check_run_post_attempts_mirror();

select setval('public.merge_window_post_attempts_id_seq',
  greatest(was.last_value, is_now.last_value), was.is_called or is_now.is_called)
from public.merge_window_post_attempts_id_seq was, public.check_run_post_attempts_id_seq is_now;
delete from public.check_run_verdicts where check_name = 'merge-window';
delete from public.check_run_post_attempts where check_name = 'merge-window';
update public.merge_window_post_attempts set installation = substr(installation, length('mirrored:') + 1)
where installation like 'mirrored:%';

delete from schema_migrations where version = 20270101063133;
